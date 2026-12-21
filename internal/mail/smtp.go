package mail

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/mail"
	"net/smtp"
	"strings"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	"sellbird/internal/config"
)

// SMTPProvider implements email sending over SMTP (STARTTLS / TLS) and reply polling over IMAP.
type SMTPProvider struct {
	Home     string
	Cfg      config.SellbirdConfig
	SMTPHost string
	SMTPPort int
	SMTPUser string
	SMTPPass string
	IMAPHost string
	IMAPPort int
	IMAPUser string
	IMAPPass string
	FromName string
	FromAddr string
}

// NewSMTPProvider builds an SMTP/IMAP provider from config and env.
func NewSMTPProvider(home string, cfg config.SellbirdConfig, env config.EnvConfig) *SMTPProvider {
	imapHost := strings.TrimSpace(env.IMAPHost)
	switch strings.ToLower(imapHost) {
	case "off", "none", "disabled", "false":
		imapHost = ""
	case "":
		if env.SMTPHost != "" {
			if strings.HasPrefix(strings.ToLower(env.SMTPHost), "smtp.") {
				imapHost = "imap." + env.SMTPHost[5:]
			} else {
				imapHost = env.SMTPHost
			}
		}
	}
	imapUser := env.IMAPUsername
	if imapUser == "" {
		imapUser = env.SMTPUsername
	}
	imapPass := env.IMAPPassword
	if imapPass == "" {
		imapPass = env.SMTPPassword
	}
	fromAddr := cfg.Persona.Email
	if fromAddr == "" {
		fromAddr = env.SMTPUsername
	}
	return &SMTPProvider{
		Home:     home,
		Cfg:      cfg,
		SMTPHost: env.SMTPHost,
		SMTPPort: env.SMTPPort,
		SMTPUser: env.SMTPUsername,
		SMTPPass: env.SMTPPassword,
		IMAPHost: imapHost,
		IMAPPort: env.IMAPPort,
		IMAPUser: imapUser,
		IMAPPass: imapPass,
		FromName: cfg.Persona.Name,
		FromAddr: fromAddr,
	}
}

func (p *SMTPProvider) Name() string { return "smtp" }

func (p *SMTPProvider) IsConfigured() bool {
	return p.SMTPHost != "" && p.SMTPUser != "" && p.SMTPPass != ""
}

func (p *SMTPProvider) SendEmail(ctx context.Context, toEmail, subject, body, threadRef, inReplyTo string) SendResult {
	if !p.IsConfigured() {
		return SendResult{Error: "SMTP not configured"}
	}
	dom := "localhost"
	if at := strings.LastIndex(p.FromAddr, "@"); at > 0 {
		dom = p.FromAddr[at+1:]
	}
	var rb [8]byte
	_, _ = rand.Read(rb[:])
	msgID := fmt.Sprintf("<%d.%s@%s>", time.Now().UnixNano(), hex.EncodeToString(rb[:]), dom)

	var buf bytes.Buffer
	fromHeader := p.FromAddr
	if p.FromName != "" {
		fromHeader = (&mail.Address{Name: p.FromName, Address: p.FromAddr}).String()
	}
	buf.WriteString("From: " + fromHeader + "\r\n")
	buf.WriteString("To: " + toEmail + "\r\n")
	buf.WriteString("Subject: " + strings.ReplaceAll(strings.ReplaceAll(subject, "\r", ""), "\n", "") + "\r\n")
	buf.WriteString("Message-ID: " + msgID + "\r\n")
	buf.WriteString("Date: " + time.Now().Format(time.RFC1123Z) + "\r\n")
	if inReplyTo != "" {
		buf.WriteString("In-Reply-To: " + inReplyTo + "\r\n")
		buf.WriteString("References: " + inReplyTo + "\r\n")
	}
	buf.WriteString("MIME-Version: 1.0\r\n")
	if htmlBody, ok := BuildHTMLWithSignature(p.Home, body, p.Cfg.Channels.Email.Signature, p.Cfg.Persona.Company); ok {
		buf.WriteString("Content-Type: text/html; charset=UTF-8\r\n\r\n")
		buf.WriteString(htmlBody)
	} else {
		buf.WriteString("Content-Type: text/plain; charset=UTF-8\r\n\r\n")
		buf.WriteString(body)
	}

	addr := fmt.Sprintf("%s:%d", p.SMTPHost, p.SMTPPort)
	auth := smtp.PlainAuth("", p.SMTPUser, p.SMTPPass, p.SMTPHost)
	var err error
	if p.SMTPPort == 465 {
		err = sendTLS(addr, p.SMTPHost, auth, p.FromAddr, toEmail, buf.Bytes())
	} else {
		err = smtp.SendMail(addr, auth, p.FromAddr, []string{toEmail}, buf.Bytes())
	}
	if err != nil {
		return SendResult{Error: err.Error()}
	}
	return SendResult{OK: true, MessageID: msgID, ThreadRef: threadRef}
}

func sendTLS(addr, host string, auth smtp.Auth, from, to string, msg []byte) error {
	conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 15 * time.Second}, "tcp", addr, &tls.Config{ServerName: host})
	if err != nil {
		return err
	}
	c, err := smtp.NewClient(conn, host)
	if err != nil {
		_ = conn.Close()
		return err
	}
	defer c.Close()
	if err := c.Auth(auth); err != nil {
		return err
	}
	if err := c.Mail(from); err != nil {
		return err
	}
	if err := c.Rcpt(to); err != nil {
		return err
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(msg); err != nil {
		return err
	}
	return w.Close()
}

func (p *SMTPProvider) FetchReplies(ctx context.Context) ([]InboundMessage, error) {
	if p.IMAPHost == "" || p.IMAPUser == "" || p.IMAPPass == "" {
		return nil, nil
	}
	addr := fmt.Sprintf("%s:%d", p.IMAPHost, p.IMAPPort)
	c, err := imapclient.DialTLS(addr, nil)
	if err != nil {
		return nil, fmt.Errorf("IMAP connect: %w", err)
	}
	defer c.Close()
	if err := c.Login(p.IMAPUser, p.IMAPPass).Wait(); err != nil {
		return nil, fmt.Errorf("IMAP login: %w", err)
	}
	defer c.Logout().Wait()

	if _, err := c.Select("INBOX", nil).Wait(); err != nil {
		return nil, err
	}
	searchData, err := c.UIDSearch(&imap.SearchCriteria{
		NotFlag: []imap.Flag{imap.FlagSeen},
	}, nil).Wait()
	if err != nil {
		return nil, err
	}
	uids := searchData.AllUIDs()
	if len(uids) == 0 {
		return nil, nil
	}
	if len(uids) > 30 {
		uids = uids[len(uids)-30:]
	}
	var seqSet imap.UIDSet
	seqSet.AddNum(uids...)
	fetchOpts := &imap.FetchOptions{
		Envelope: true,
		BodySection: []*imap.FetchItemBodySection{
			{Specifier: imap.PartSpecifierNone, Peek: false},
		},
	}
	msgs, err := c.Fetch(seqSet, fetchOpts).Collect()
	if err != nil {
		return nil, err
	}
	var out []InboundMessage
	for _, m := range msgs {
		if m.Envelope == nil {
			continue
		}
		var rawBody string
		for _, bs := range m.BodySection {
			if parsed, err := mail.ReadMessage(bytes.NewReader(bs.Bytes)); err == nil {
				b, _ := io.ReadAll(io.LimitReader(parsed.Body, 128*1024))
				rawBody = string(b)
				break
			}
		}
		fromEmail, fromName := "", ""
		if len(m.Envelope.From) > 0 {
			fromEmail = strings.ToLower(m.Envelope.From[0].Addr())
			fromName = m.Envelope.From[0].Name
		}
		inReplyTo := ""
		if len(m.Envelope.InReplyTo) > 0 {
			inReplyTo = m.Envelope.InReplyTo[0]
		}
		msgID := m.Envelope.MessageID
		if msgID == "" {
			msgID = fmt.Sprintf("imap-uid-%d", m.UID)
		}
		out = append(out, InboundMessage{
			ID:        msgID,
			FromEmail: fromEmail,
			FromName:  fromName,
			ToEmail:   p.FromAddr,
			Subject:   m.Envelope.Subject,
			Body:      StripQuotedReply(rawBody),
			MessageID: m.Envelope.MessageID,
			InReplyTo: inReplyTo,
			IsBounce:  LooksLikeBounce(fromEmail, m.Envelope.Subject, rawBody),
		})
	}
	return out, nil
}
