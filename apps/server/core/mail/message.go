// SPDX-License-Identifier: AGPL-3.0-only

package mail

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"net/textproto"
	"strings"
	"time"

	"github.com/pulseward/pulseward/apps/server/kernel"
)

// build renders msg as an RFC 5322 message with CRLF line endings: text/plain, or
// multipart/alternative (text, then HTML) when msg has HTML. Bodies are quoted-printable UTF-8;
// the subject and the sender's name are RFC 2047 encoded when they are not plain ASCII. An
// Unsubscribe URL becomes List-Unsubscribe with List-Unsubscribe-Post (RFC 8058 one-click).
func build(from *mail.Address, msg kernel.Mail, now time.Time) []byte {
	var b bytes.Buffer
	header := func(k, v string) { b.WriteString(k + ": " + v + "\r\n") }
	to := make([]string, len(msg.To))
	for i, a := range msg.To {
		to[i] = (&mail.Address{Address: a}).String()
	}
	header("From", from.String())
	header("To", strings.Join(to, ", "))
	header("Subject", mime.QEncoding.Encode("utf-8", oneLine(msg.Subject)))
	header("Date", now.Format(time.RFC1123Z))
	header("Message-ID", messageID(from.Address))
	if msg.Unsubscribe != "" { // validated: absolute http(s), printable ASCII without <>,"
		header("List-Unsubscribe", "<"+msg.Unsubscribe+">")
		header("List-Unsubscribe-Post", "List-Unsubscribe=One-Click")
	}
	header("MIME-Version", "1.0")
	if msg.HTML == "" {
		header("Content-Type", "text/plain; charset=utf-8")
		header("Content-Transfer-Encoding", "quoted-printable")
		b.WriteString("\r\n")
		writeQP(&b, msg.Text)
		return b.Bytes()
	}
	mw := multipart.NewWriter(&b)
	header("Content-Type", `multipart/alternative; boundary="`+mw.Boundary()+`"`)
	b.WriteString("\r\n")
	for _, part := range []struct{ typ, body string }{{"text/plain", msg.Text}, {"text/html", msg.HTML}} {
		w, _ := mw.CreatePart(textproto.MIMEHeader{
			"Content-Type":              {part.typ + "; charset=utf-8"},
			"Content-Transfer-Encoding": {"quoted-printable"},
		})
		writeQP(w, part.body)
	}
	_ = mw.Close()
	return b.Bytes()
}

func writeQP(w io.Writer, s string) {
	qp := quotedprintable.NewWriter(w)
	_, _ = qp.Write([]byte(s))
	_ = qp.Close()
}

// oneLine keeps a header value on one line (no header injection) and at most 200 characters.
func oneLine(s string) string {
	return cut(strings.Join(strings.Fields(s), " "), 200)
}

func messageID(from string) string {
	domain := "localhost"
	if at := strings.LastIndexByte(from, '@'); at >= 0 {
		domain = from[at+1:]
	}
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return "<" + hex.EncodeToString(b) + "@" + domain + ">"
}
