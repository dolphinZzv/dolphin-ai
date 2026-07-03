package main

import (
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime"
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

// mimePart holds the content type and body of a MIME part.
type mimePart struct {
	contentType string
	body        string
}

// buildMessage constructs a MIME message.
// HTML mode: single text/html part with Content-Transfer-Encoding: base64
// for non-ASCII content.
// Markdown mode: multipart/alternative (text/plain + text/html via goldmark).
func buildMessage(from, to, subject, body string, asHTML bool) string {
	var buf strings.Builder

	buf.WriteString("From: " + from + "\r\n")
	buf.WriteString("To: " + to + "\r\n")
	buf.WriteString("Subject: " + mimeEncodeHeader(subject) + "\r\n")

	if asHTML {
		if !strings.Contains(body, "<html") {
			body = "<html><body>\r\n" + body + "\r\n</body></html>"
		}
		writeSinglePart(&buf, "text/html", body)
		return buf.String()
	}

	// Markdown → multipart/alternative.
	htmlBuf := new(strings.Builder)
	if err := goldmark.Convert([]byte(body), htmlBuf); err != nil {
		writeSinglePart(&buf, "text/plain", body)
		return buf.String()
	}

	boundary := "=_mail_cli_boundary"
	buf.WriteString("MIME-Version: 1.0\r\n")
	fmt.Fprintf(&buf, "Content-Type: multipart/alternative; boundary=%q\r\n", boundary)
	buf.WriteString("\r\n")

	writePart(&buf, boundary, "text/plain", body, false)
	writePart(&buf, boundary, "text/html", htmlBuf.String(), true)

	buf.WriteString("--" + boundary + "--\r\n")
	return buf.String()
}

// writeSinglePart appends a single-part MIME body with appropriate encoding.
func writeSinglePart(buf *strings.Builder, contentType, body string) {
	body = normalizeCRLF(body)
	enc, encoded := encodeBody(body)

	buf.WriteString("MIME-Version: 1.0\r\n")
	fmt.Fprintf(buf, "Content-Type: %s; charset=\"UTF-8\"\r\n", contentType)
	if enc != "" {
		fmt.Fprintf(buf, "Content-Transfer-Encoding: %s\r\n", enc)
	}
	buf.WriteString("\r\n")
	buf.WriteString(encoded)
}

// writePart appends a multipart MIME sub-part.
func writePart(buf *strings.Builder, boundary, contentType, body string, isHTML bool) {
	buf.WriteString("--" + boundary + "\r\n")

	if isHTML {
		body = "<html><body>\r\n" + body + "\r\n</body></html>"
	}
	body = normalizeCRLF(body)
	enc, encoded := encodeBody(body)

	fmt.Fprintf(buf, "Content-Type: %s; charset=\"UTF-8\"\r\n", contentType)
	if enc != "" {
		fmt.Fprintf(buf, "Content-Transfer-Encoding: %s\r\n", enc)
	}
	buf.WriteString("\r\n")
	buf.WriteString(encoded)
	buf.WriteString("\r\n")
}

// encodeBody returns (encoding-name, encoded-body). Uses base64 for non-ASCII.
func encodeBody(s string) (string, string) {
	if isASCII(s) {
		return "", s
	}
	return "base64", base64.StdEncoding.EncodeToString([]byte(s))
}

// normalizeCRLF converts all line endings to CRLF.
func normalizeCRLF(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.ReplaceAll(s, "\n", "\r\n")
}

// mimeEncodeHeader encodes a string for use in MIME headers per RFC 2047.
func mimeEncodeHeader(s string) string {
	if isASCII(s) {
		return s
	}
	return mime.BEncoding.Encode("UTF-8", s)
}

func isASCII(s string) bool {
	for _, r := range s {
		if r > 127 {
			return false
		}
	}
	return true
}
