package main

import (
	"bufio"
	"context"
	"embed"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"sellbird/internal/cli"
)

//go:embed web prompts skills sellbird.yaml .env.example
var embeddedAssets embed.FS

func init() {
	initTermuxNetAndTLS()
}

func initTermuxNetAndTLS() {
	prefix := os.Getenv("PREFIX")
	if prefix == "" {
		if _, err := os.Stat("/data/data/com.termux/files/usr"); err == nil {
			prefix = "/data/data/com.termux/files/usr"
		}
	}
	if os.Getenv("SSL_CERT_FILE") == "" && prefix != "" {
		cert := filepath.Join(prefix, "etc", "tls", "cert.pem")
		if _, err := os.Stat(cert); err == nil {
			_ = os.Setenv("SSL_CERT_FILE", cert)
		}
	}
	if _, err := os.Stat("/etc/resolv.conf"); err == nil {
		return
	}
	var servers []string
	if prefix != "" {
		if f, err := os.Open(filepath.Join(prefix, "etc", "resolv.conf")); err == nil {
			sc := bufio.NewScanner(f)
			for sc.Scan() {
				fields := strings.Fields(sc.Text())
				if len(fields) >= 2 && fields[0] == "nameserver" {
					servers = append(servers, net.JoinHostPort(fields[1], "53"))
				}
			}
			_ = f.Close()
		}
	}
	if len(servers) == 0 {
		servers = []string{"1.1.1.1:53", "8.8.8.8:53"}
	}
	net.DefaultResolver = &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
			d := net.Dialer{Timeout: 5 * time.Second}
			var lastErr error
			for _, srv := range servers {
				conn, err := d.DialContext(ctx, "udp", srv)
				if err == nil {
					return conn, nil
				}
				lastErr = err
			}
			return nil, lastErr
		},
	}
}

func main() {
	os.Exit(cli.Run(os.Args[1:], embeddedAssets))
}
