package main

import (
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/smtp"
	"os"
	"strings"
	"text/template"

	"github.com/spf13/cobra"
	"github.com/yuin/goldmark"
)

var tlsDialer = tls.Dial

func newSendCmd(cfg *Config) *cobra.Command {
	var to, subject, bodyFile, tmplFile, dataJSON string
	var asHTML bool

	cmd := &cobra.Command{
		Use:   "send",
		Short: "Send an email via SMTP",
		RunE: func(cmd *cobra.Command, args []string) error {
			body := strings.Join(args, " ")
			if body == "" && bodyFile != "" {
				data, err := os.ReadFile(bodyFile)
				if err != nil {
					return fmt.Errorf("read body file: %w", err)
				}
				body = string(data)
			}

			// Template mode: render template with data.
			if tmplFile != "" {
				tc, err := os.ReadFile(tmplFile)
				if err != nil {
					return fmt.Errorf("read template file: %w", err)
				}
				var tdata any
				if dataJSON != "" {
					if err := json.Unmarshal([]byte(dataJSON), &tdata); err != nil {
						return fmt.Errorf("parse template data: %w", err)
					}
				}
				tmpl, err := template.New(tmplFile).Parse(string(tc))
				if err != nil {
					return fmt.Errorf("parse template: %w", err)
				}
				var buf strings.Builder
				if err := tmpl.Execute(&buf, tdata); err != nil {
					return fmt.Errorf("render template: %w", err)
				}
				body = buf.String()
			}

			if body == "" {
				return fmt.Errorf("body is required (provide as argument, --file, or --template)")
			}
			if to == "" {
				return fmt.Errorf("recipient (--to) is required")
			}

			return sendMail(cfg, to, subject, body, asHTML)
		},
	}

	cmd.Flags().StringVar(&to, "to", "", "Recipient email address")
	cmd.Flags().StringVar(&subject, "subject", "", "Email subject")
	cmd.Flags().StringVar(&bodyFile, "file", "", "Read body from file")
	cmd.Flags().StringVar(&tmplFile, "template", "", "Go template file for body")
	cmd.Flags().StringVar(&dataJSON, "data", "", "JSON data for template rendering")
	cmd.Flags().BoolVar(&asHTML, "html", false, "Treat body as raw HTML (skip markdown rendering)")

	return cmd
}

func sendMail(cfg *Config, to, subject, body string, asHTML bool) error {
	from := cfg.Email

	msg := buildMessage(from, to, subject, body, asHTML)

	tlsCfg := &tls.Config{ServerName: cfg.SMTPServer}
	conn, err := tlsDialer("tcp", cfg.SMTPAddr(), tlsCfg)
	if err != nil {
		return fmt.Errorf("smtp connect: %w", err)
	}

	client, err := smtp.NewClient(conn, cfg.SMTPServer)
	if err != nil {
		_ = conn.Close()
		return fmt.Errorf("smtp client: %w", err)
	}
	defer func() { _ = client.Close() }()

	auth := smtp.PlainAuth("", from, cfg.Password, cfg.SMTPServer)
	if err := client.Auth(auth); err != nil {
		return fmt.Errorf("smtp auth: %w", err)
	}
	if err := client.Mail(from); err != nil {
		return fmt.Errorf("smtp mail from: %w", err)
	}
	if err := client.Rcpt(to); err != nil {
		return fmt.Errorf("smtp rcpt: %w", err)
	}

	w, err := client.Data()
	if err != nil {
		return fmt.Errorf("smtp data: %w", err)
	}
	if _, err := io.WriteString(w, msg); err != nil {
		_ = w.Close()
		return fmt.Errorf("smtp write: %w", err)
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("smtp close: %w", err)
	}

	fmt.Fprintf(os.Stderr, "email sent to %s\n", to)
	return nil
}

// buildMessage constructs a MIME message.
// In HTML mode body is used as-is, wrapped with <html><body> if not already.
// In markdown mode (default), body is rendered through goldmark and sent as
// multipart/alternative (text/plain + text/html).
func buildMessage(from, to, subject, body string, asHTML bool) string {
	var buf strings.Builder

	buf.WriteString("From: " + from + "\r\n")
	buf.WriteString("To: " + to + "\r\n")
	buf.WriteString("Subject: " + subject + "\r\n")

	if asHTML {
		if !strings.Contains(body, "<html") {
			body = "<html><body>\n" + body + "\n</body></html>"
		}
		buf.WriteString("MIME-Version: 1.0\r\n")
		buf.WriteString("Content-Type: text/html; charset=\"UTF-8\"\r\n")
		buf.WriteString("\r\n")
		buf.WriteString(body)
		return buf.String()
	}

	// Render markdown to HTML.
	htmlBuf := new(strings.Builder)
	if err := goldmark.Convert([]byte(body), htmlBuf); err != nil {
		buf.WriteString("MIME-Version: 1.0\r\n")
		buf.WriteString("Content-Type: text/plain; charset=\"UTF-8\"\r\n")
		buf.WriteString("\r\n")
		buf.WriteString(body)
		return buf.String()
	}

	boundary := "=_mail_cli_boundary"
	buf.WriteString("MIME-Version: 1.0\r\n")
	fmt.Fprintf(&buf, "Content-Type: multipart/alternative; boundary=%q\r\n", boundary)
	buf.WriteString("\r\n")
	buf.WriteString("--" + boundary + "\r\n")
	buf.WriteString("Content-Type: text/plain; charset=\"UTF-8\"\r\n")
	buf.WriteString("\r\n")
	buf.WriteString(body)
	buf.WriteString("\r\n")
	buf.WriteString("--" + boundary + "\r\n")
	buf.WriteString("Content-Type: text/html; charset=\"UTF-8\"\r\n")
	buf.WriteString("\r\n")
	buf.WriteString("<html><body>\n")
	buf.WriteString(htmlBuf.String())
	buf.WriteString("\n</body></html>\r\n")
	buf.WriteString("\r\n")
	buf.WriteString("--" + boundary + "--\r\n")

	return buf.String()
}
