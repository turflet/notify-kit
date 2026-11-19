package brevo

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"mime"
	"net"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"strings"
	"time"

	domain "github.com/vishalyadav0987/notifykit/notification"
)

// SMTPConfig is one project's decrypted Brevo SMTP configuration.
type SMTPConfig struct {
	From     string
	FromName string
	Username string
	Password string
	Host     string
	Port     string
}

type SMTPEmailProvider struct {
	from     string
	header   string // rendered From header
	username string
	password string
	host     string
	port     string
}

func NewSMTPEmailProvider(cfg SMTPConfig) (*SMTPEmailProvider, error) {
	if cfg.From == "" || cfg.Username == "" || cfg.Password == "" ||
		cfg.Host == "" || cfg.Port == "" {
		return nil, fmt.Errorf("missing SMTP configuration (from, username, password, host, port are required)")
	}

	if strings.ContainsAny(cfg.From+cfg.FromName, "\r\n") {
		return nil, fmt.Errorf("invalid SMTP sender: header injection characters")
	}

	header := cfg.From
	if cfg.FromName != "" {
		header = (&mail.Address{Name: cfg.FromName, Address: cfg.From}).String()
	}

	return &SMTPEmailProvider{
		from:     cfg.From,
		header:   header,
		username: cfg.Username,
		password: cfg.Password,
		host:     cfg.Host,
		port:     cfg.Port,
	}, nil
}

// Verify connects, negotiates STARTTLS and authenticates without sending.
func (s *SMTPEmailProvider) Verify(ctx context.Context) error {
	client, closeConn, err := s.dial(ctx)
	if err != nil {
		return err
	}
	defer closeConn()
	_ = client.Quit()
	return nil
}

// dial opens an authenticated STARTTLS session.
func (s *SMTPEmailProvider) dial(ctx context.Context) (*smtp.Client, func(), error) {
	dialer := net.Dialer{Timeout: 10 * time.Second}
	conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(s.host, s.port))
	if err != nil {
		return nil, nil, domain.NewProviderError(domain.ProviderErrorTransient, "SMTP_CONNECT", "connect to SMTP server", err)
	}
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	} else {
		_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
	}
	client, err := smtp.NewClient(conn, s.host)
	if err != nil {
		conn.Close()
		return nil, nil, domain.NewProviderError(domain.ProviderErrorTransient, "SMTP_CONNECT", "create SMTP client", err)
	}
	closeConn := func() { client.Close() }
	if ok, _ := client.Extension("STARTTLS"); !ok {
		closeConn()
		return nil, nil, domain.NewProviderError(domain.ProviderErrorPermanent, "SMTP_STARTTLS_UNAVAILABLE", "SMTP server does not support STARTTLS", nil)
	}
	if err := client.StartTLS(&tls.Config{ServerName: s.host, MinVersion: tls.VersionTLS12}); err != nil {
		closeConn()
		return nil, nil, domain.NewProviderError(domain.ProviderErrorTransient, "SMTP_TLS_FAILED", "failed to establish SMTP TLS connection", err)
	}
	if err := client.Auth(smtp.PlainAuth("", s.username, s.password, s.host)); err != nil {
		closeConn()
		return nil, nil, classifySMTPError("AUTH", err)
	}
	return client, closeConn, nil
}

func (s *SMTPEmailProvider) Send(
	ctx context.Context,
	to string,
	subject string,
	htmlBody string,
) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	if strings.ContainsAny(to, "\r\n") ||
		strings.ContainsAny(subject, "\r\n") ||
		strings.ContainsAny(s.from, "\r\n") {
		return fmt.Errorf("invalid email header")
	}

	client, closeConn, err := s.dial(ctx)
	if err != nil {
		return err
	}
	defer closeConn()

	if err := client.Mail(s.from); err != nil {
		return classifySMTPError("MAIL FROM", err)
	}

	// Step 5: Set recipient.
	if err := client.Rcpt(to); err != nil {
		return classifySMTPError("RCPT TO", err)
	}

	// Step 6: Start message transmission.
	writer, err := client.Data()
	if err != nil {
		return classifySMTPError("DATA", err)
	}

	message := fmt.Sprintf(
		"From: %s\r\n"+
			"To: %s\r\n"+
			"Subject: %s\r\n"+
			"Date: %s\r\n"+
			"MIME-Version: 1.0\r\n"+
			"Content-Type: text/html; charset=UTF-8\r\n"+
			"\r\n"+
			"%s",
		s.header,
		to,
		mime.QEncoding.Encode("utf-8", subject),
		time.Now().UTC().Format(time.RFC1123Z),
		htmlBody,
	)

	if _, err := writer.Write([]byte(message)); err != nil {
		_ = writer.Close()
		return classifySMTPError("WRITE MESSAGE", err)
	}

	// Step 7: Close DATA writer.
	// A successful Close means the SMTP server accepted the message.
	if err := writer.Close(); err != nil {
		return classifySMTPError("FINISH MESSAGE", err)
	}

	// Do not report failure just because QUIT fails.
	// The server has already accepted the message after successful DATA Close.
	_ = client.Quit()

	return nil
}

func classifySMTPError(
	operation string,
	err error,
) error {
	if err == nil {
		return nil
	}

	var smtpErr *textproto.Error

	if errors.As(err, &smtpErr) {
		switch {
		case smtpErr.Code >= 400 && smtpErr.Code < 500:
			return domain.NewProviderError(
				domain.ProviderErrorTransient,
				"SMTP_TEMPORARY",
				"temporary SMTP rejection during "+operation,
				err,
			)

		case smtpErr.Code >= 500 && smtpErr.Code < 600:
			return domain.NewProviderError(
				domain.ProviderErrorPermanent,
				"SMTP_PERMANENT",
				"permanent SMTP rejection during "+operation,
				err,
			)
		}
	}

	var netErr net.Error

	if errors.As(err, &netErr) && netErr.Timeout() {
		return domain.NewProviderError(
			domain.ProviderErrorAmbiguous,
			"SMTP_TIMEOUT",
			"SMTP operation timed out during "+operation,
			err,
		)
	}

	return domain.NewProviderError(
		domain.ProviderErrorAmbiguous,
		"SMTP_UNKNOWN",
		"SMTP outcome is uncertain during "+operation,
		err,
	)
}

var (
	_ domain.EmailProvider = (*SMTPEmailProvider)(nil)
	_ domain.Verifier      = (*SMTPEmailProvider)(nil)
)
