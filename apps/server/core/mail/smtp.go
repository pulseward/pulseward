// SPDX-License-Identifier: AGPL-3.0-only

package mail

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/smtp"
	"net/textproto"
	"strconv"
	"time"
)

const (
	dialTimeout = 15 * time.Second
	// sessionTimeout bounds one whole SMTP conversation.
	sessionTimeout = time.Minute
)

// sendError is a delivery failure safe to log and show: the stage and the reply code or a coarse
// class, never the server's reply text (it may echo addresses) nor network details (host IPs,
// certificate names: the delivery log is shown to org admins). detail is the underlying error,
// logged once server-side.
type sendError struct {
	msg       string
	permanent bool
	detail    string
}

func (e *sendError) Error() string { return e.msg }

// Permanent reports a failure retrying cannot fix: a 5xx reply, a TLS or configuration problem.
func (e *sendError) Permanent() bool { return e.permanent }

// classify turns an error of stage ("connect", "authentication", "recipient", ...) into a sendError.
func classify(stage string, err error) error {
	var se *sendError
	if errors.As(err, &se) {
		return se
	}
	var tp *textproto.Error
	if errors.As(err, &tp) {
		return &sendError{msg: fmt.Sprintf("SMTP %s rejected (%d)", stage, tp.Code), permanent: tp.Code >= 500}
	}
	e := &sendError{msg: "SMTP " + stage + " failed", detail: err.Error()}
	var ne net.Error
	var dns *net.DNSError
	var unknownCA x509.UnknownAuthorityError
	var hostErr x509.HostnameError
	var invalid x509.CertificateInvalidError
	var alert tls.AlertError
	var recHdr tls.RecordHeaderError
	switch {
	case errors.As(err, &ne) && ne.Timeout():
		e.msg = "SMTP " + stage + " timed out"
	case errors.As(err, &dns):
		e.msg = "SMTP server name could not be resolved"
	case errors.As(err, &unknownCA) || errors.As(err, &hostErr) || errors.As(err, &invalid):
		e.msg, e.permanent = "SMTP server certificate is not valid for the host", true
	case errors.As(err, &alert) || errors.As(err, &recHdr) || stage == "TLS handshake" || stage == "STARTTLS":
		e.msg = "SMTP TLS handshake failed"
	case stage == "connect":
		e.msg = "SMTP connection failed"
	}
	return e
}

func (c Config) tlsConf() *tls.Config {
	if c.tlsConfig != nil {
		return c.tlsConfig
	}
	return &tls.Config{ServerName: c.Host, MinVersion: tls.VersionTLS12}
}

// outgoing is one SMTP transaction: the envelope recipients and the rendered message.
type outgoing struct {
	to   []string
	data []byte
}

// deliver sends msgs over one SMTP conversation, one transaction each: connect (implicit TLS for
// "tls"), EHLO, STARTTLS (required for "starttls"), AUTH PLAIN when a username is set, then per
// message MAIL, RCPT, DATA. It returns one error per message (nil = accepted). A failure before
// the first transaction fails them all; a rejected message is followed by RSET and the next one; a
// broken connection fails the rest. The whole conversation is bounded by dialTimeout+sessionTimeout.
func deliver(ctx context.Context, cfg Config, msgs []outgoing) []error {
	errs := make([]error, len(msgs))
	all := func(err error) []error {
		for i := range errs {
			errs[i] = err
		}
		return errs
	}
	d := net.Dialer{Timeout: dialTimeout}
	conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port)))
	if err != nil {
		return all(classify("connect", err))
	}
	_ = conn.SetDeadline(time.Now().Add(sessionTimeout))
	if cfg.TLS == "tls" {
		tc := tls.Client(conn, cfg.tlsConf())
		if err := tc.HandshakeContext(ctx); err != nil {
			_ = conn.Close()
			return all(classify("TLS handshake", err))
		}
		conn = tc
	}
	c, err := smtp.NewClient(conn, cfg.Host) // reads the greeting; knows the conn is TLS
	if err != nil {
		_ = conn.Close()
		return all(classify("greeting", err))
	}
	defer c.Close()
	if err := c.Hello(cfg.helo); err != nil {
		return all(classify("EHLO", err))
	}
	if cfg.TLS == "starttls" {
		if ok, _ := c.Extension("STARTTLS"); !ok {
			return all(&sendError{msg: "SMTP server does not offer STARTTLS (set PULSEWARD_SMTP_TLS=tls for port 465)", permanent: true})
		}
		if err := c.StartTLS(cfg.tlsConf()); err != nil {
			return all(classify("STARTTLS", err))
		}
	}
	if cfg.Username != "" {
		if ok, _ := c.Extension("AUTH"); !ok {
			return all(&sendError{msg: "SMTP server does not offer authentication", permanent: true})
		}
		if err := c.Auth(smtp.PlainAuth("", cfg.Username, cfg.Password, cfg.Host)); err != nil {
			return all(classify("authentication", err))
		}
	}
	for i, msg := range msgs {
		err := transaction(c, cfg.From.Address, msg)
		if err == nil {
			continue
		}
		errs[i] = classify(stageOf(err), err)
		// A reply (textproto.Error) leaves the conversation usable after RSET; anything else
		// (timeout, closed connection) fails the remaining messages too.
		var tp *textproto.Error
		if !errors.As(err, &tp) || c.Reset() != nil {
			for j := i + 1; j < len(msgs); j++ {
				errs[j] = errs[i]
			}
			return errs
		}
	}
	_ = c.Quit()
	return errs
}

// stagedError keeps the stage of a transaction error until deliver classifies it.
type stagedError struct {
	stage string
	err   error
}

func (e *stagedError) Error() string { return e.err.Error() }
func (e *stagedError) Unwrap() error { return e.err }

func stageOf(err error) string {
	var se *stagedError
	if errors.As(err, &se) {
		return se.stage
	}
	return "message"
}

// transaction sends one message: MAIL, RCPT per recipient, DATA.
func transaction(c *smtp.Client, from string, msg outgoing) error {
	if err := c.Mail(from); err != nil {
		return &stagedError{"sender", err}
	}
	for _, rcpt := range msg.to {
		if err := c.Rcpt(rcpt); err != nil {
			return &stagedError{"recipient", err}
		}
	}
	w, err := c.Data()
	if err != nil {
		return &stagedError{"message", err}
	}
	if _, err := w.Write(msg.data); err != nil {
		return &stagedError{"message", err}
	}
	if err := w.Close(); err != nil { // the server's verdict on the message
		return &stagedError{"message", err}
	}
	return nil
}
