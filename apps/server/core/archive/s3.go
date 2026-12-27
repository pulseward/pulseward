// SPDX-License-Identifier: AGPL-3.0-only

package archive

import (
	"bytes"
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/md5" //nolint:gosec // Content-MD5 is S3's transfer checksum, required by buckets with Object Lock
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/pulseward/pulseward/apps/server/internal/safehttp"
)

// The part of the S3 API archiving needs: PutObject and multipart uploads, signed with AWS
// Signature Version 4, path-style URLs (every S3-compatible store takes those). Bucket, region and
// keys are validated or built from slugs and dates, so nothing in a path needs escaping.

const (
	// partSize: files up to this size go up in one request, larger ones in parts of it (S3 allows
	// 10000 parts of at least 5 MiB). It is also the memory an upload takes.
	partSize   = 16 << 20
	putTimeout = 5 * time.Minute // per request
)

type bucket struct {
	client                                 *http.Client
	endpoint, region, name, access, secret string
}

// errUpload marks failures of the bucket (or the way to it), as opposed to reading the data.
type errUpload struct{ msg string }

func (e *errUpload) Error() string { return e.msg }

// errNoS3: any web server may answer 200. Data is deleted on the word of the storage, so it has to be one.
var errNoS3 = &errUpload{"the endpoint does not answer like S3 storage"}

var s3CodeRe = regexp.MustCompile(`^[A-Za-z]{1,64}$`)

// hints say what to check for the usual refusals.
var hints = map[string]string{
	"AccessDenied":                 "the access key may not write to this bucket (s3:PutObject)",
	"InvalidAccessKeyId":           "the access key does not exist there",
	"SignatureDoesNotMatch":        "the secret key is wrong",
	"NoSuchBucket":                 "the bucket does not exist",
	"PermanentRedirect":            "the bucket is in another region",
	"AuthorizationHeaderMalformed": "the region is wrong",
	"RequestTimeTooSkewed":         "the clock of this server is wrong",
}

func (b *bucket) do(ctx context.Context, method, key, query string, body []byte) (http.Header, []byte, error) {
	ctx, cancel := context.WithTimeout(ctx, putTimeout)
	defer cancel()
	target := b.endpoint + "/" + b.name + "/" + key
	if query != "" {
		target += "?" + query
	}
	req, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(body))
	if err != nil {
		return nil, nil, &errUpload{"invalid address"}
	}
	if len(body) > 0 {
		sum := md5.Sum(body) //nolint:gosec // see the import
		req.Header.Set("Content-MD5", base64.StdEncoding.EncodeToString(sum[:]))
	}
	sign(req, body, b.region, b.access, b.secret, time.Now())
	resp, err := b.client.Do(req)
	if err != nil {
		if ue, ok := errors.AsType[*url.Error](err); ok {
			err = ue.Err // without the URL
		}
		if errors.Is(err, safehttp.ErrBlocked) {
			return nil, nil, &errUpload{"the endpoint is not a public address"}
		}
		return nil, nil, &errUpload{"no connection: " + err.Error()}
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(io.LimitReader(resp.Body, safehttp.MaxBody))
	if err != nil {
		return nil, nil, &errUpload{"the answer was cut off"}
	}
	var e struct {
		XMLName xml.Name
		Code    string
	}
	_ = xml.Unmarshal(answer, &e)
	// Completing a multipart upload can fail with status 200.
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent || e.XMLName.Local == "Error" {
		msg := fmt.Sprintf("the storage answered %d", resp.StatusCode)
		if s3CodeRe.MatchString(e.Code) { // the rest of the answer is not shown: it may come from anywhere
			msg += " " + e.Code
			if h := hints[e.Code]; h != "" {
				msg += ": " + h
			}
		}
		return nil, nil, &errUpload{msg}
	}
	return resp.Header, answer, nil
}

// sign adds the headers of AWS Signature Version 4. Every x-amz header, the host and nothing else is signed.
func sign(req *http.Request, body []byte, region, access, secret string, now time.Time) {
	stamp := now.UTC().Format("20060102T150405Z")
	hash := hexSum(body)
	req.Header.Set("X-Amz-Date", stamp)
	req.Header.Set("X-Amz-Content-Sha256", hash)
	const signed = "host;x-amz-content-sha256;x-amz-date"
	canonical := strings.Join([]string{req.Method, cmp.Or(req.URL.EscapedPath(), "/"), req.URL.RawQuery,
		"host:" + req.URL.Host, "x-amz-content-sha256:" + hash, "x-amz-date:" + stamp, "", signed, hash}, "\n")
	scope := stamp[:8] + "/" + region + "/s3/aws4_request"
	key := []byte("AWS4" + secret)
	for _, s := range []string{stamp[:8], region, "s3", "aws4_request"} {
		key = mac(key, s)
	}
	sig := hex.EncodeToString(mac(key, "AWS4-HMAC-SHA256\n"+stamp+"\n"+scope+"\n"+hexSum([]byte(canonical))))
	req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+access+"/"+scope+",SignedHeaders="+signed+",Signature="+sig)
}

func hexSum(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

func mac(key []byte, s string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(s))
	return h.Sum(nil)
}

type part struct {
	PartNumber int
	ETag       string
}

// upload writes an object of unknown size. Nothing exists in the bucket before finish.
type upload struct {
	ctx   context.Context
	b     *bucket
	key   string
	buf   bytes.Buffer
	id    string // multipart upload, once the first part is full
	parts []part
	size  int64
}

func (u *upload) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		k := min(len(p), partSize-u.buf.Len())
		u.buf.Write(p[:k])
		p = p[k:]
		if u.buf.Len() == partSize {
			if err := u.flush(); err != nil {
				return 0, err
			}
		}
	}
	u.size += int64(n)
	return n, nil
}

func (u *upload) flush() error {
	if u.id == "" {
		_, answer, err := u.b.do(u.ctx, http.MethodPost, u.key, "uploads=", nil)
		if err != nil {
			return err
		}
		var r struct{ UploadId string }
		if xml.Unmarshal(answer, &r) != nil || r.UploadId == "" {
			return &errUpload{"the storage does not support multipart uploads"}
		}
		u.id = r.UploadId
	}
	n := len(u.parts) + 1
	h, _, err := u.b.do(u.ctx, http.MethodPut, u.key, "partNumber="+strconv.Itoa(n)+"&"+u.query(), u.buf.Bytes())
	if err != nil {
		return err
	}
	if h.Get("ETag") == "" {
		return errNoS3
	}
	u.parts = append(u.parts, part{n, h.Get("ETag")})
	u.buf.Reset()
	return nil
}

func (u *upload) query() string {
	return strings.ReplaceAll(url.Values{"uploadId": {u.id}}.Encode(), "+", "%20")
}

func (u *upload) finish() error {
	if u.id == "" {
		h, _, err := u.b.do(u.ctx, http.MethodPut, u.key, "", u.buf.Bytes())
		if err == nil && h.Get("ETag") == "" {
			return errNoS3
		}
		return err
	}
	if u.buf.Len() > 0 {
		if err := u.flush(); err != nil {
			return err
		}
	}
	body, err := xml.Marshal(struct {
		XMLName xml.Name `xml:"CompleteMultipartUpload"`
		Part    []part
	}{Part: u.parts})
	if err != nil {
		return err
	}
	_, answer, err := u.b.do(u.ctx, http.MethodPost, u.key, u.query(), body)
	if err != nil {
		return err
	}
	var r struct{ XMLName xml.Name }
	if xml.Unmarshal(answer, &r) != nil || r.XMLName.Local != "CompleteMultipartUploadResult" {
		return errNoS3
	}
	return nil
}

func (u *upload) written() int64 { return u.size }

// abort frees the parts of an unfinished upload, also after ctx ended.
func (u *upload) abort() {
	if u.id != "" {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(u.ctx), 10*time.Second)
		defer cancel()
		_, _, _ = u.b.do(ctx, http.MethodDelete, u.key, u.query(), nil)
	}
}
