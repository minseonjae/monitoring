package proto

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"strconv"
	"time"
)

// Request signing. The host secret never travels after enrollment: each
// request carries an HMAC over method, path, a millisecond timestamp and
// the body hash. The server keeps only SHA-256(secret), which is the key.
const (
	HdrHost = "X-Mon-Host"
	HdrTime = "X-Mon-Time" // unix milliseconds, strictly increasing per host
	HdrSig  = "X-Mon-Sig"  // hex HMAC-SHA256
	HdrPins = "X-Mon-Pins" // comma-separated server pins the agent accepts

	// SignSkew is how far the agent's clock may be from the server's.
	SignSkew = 2 * time.Minute
)

// Texts of the server's 401 answers for a push whose signature was valid
// but whose time was not (replay, clock off). The agent tells them apart
// from a refused key: they say nothing about the host's credentials.
const (
	AuthReplayMsg   = "인증 실패: 이미 받은 요청입니다"
	AuthClockPrefix = "인증 실패: 서버와 시계가 " // + details and NTP advice
)

// SigningKey derives the HMAC key from a host secret.
func SigningKey(secret string) []byte {
	sum := sha256.Sum256([]byte(secret))
	return sum[:]
}

// SignMessage is what gets signed.
func SignMessage(method, path string, tsMs int64, body []byte) []byte {
	bh := sha256.Sum256(body)
	return []byte(method + "\n" + path + "\n" + strconv.FormatInt(tsMs, 10) + "\n" + hex.EncodeToString(bh[:]))
}

func Sign(key, msg []byte) []byte {
	m := hmac.New(sha256.New, key)
	m.Write(msg)
	return m.Sum(nil)
}

// PinOf is a certificate's public-key pin in curl's --pinnedpubkey format:
// "sha256//" + base64(SHA-256(SubjectPublicKeyInfo)).
func PinOf(c *x509.Certificate) string {
	sum := sha256.Sum256(c.RawSubjectPublicKeyInfo)
	return "sha256//" + base64.StdEncoding.EncodeToString(sum[:])
}
