// Package signapi is the signer's wire format: the bodies the signer
// (signer/) reads and writes, and kmod-sign's client (internal/signerclient)
// sends and reads.
package signapi

// Request is the body of POST /sign/<key>.
type Request struct {
	Digest []byte `json:"digest"` // base64 in JSON
}

// Response is the answer to POST /sign/<key>.
type Response struct {
	Key       string `json:"key"`
	Signature []byte `json:"signature"` // base64 in JSON
}

// Error is the body of every answer but a signature or GET /.
type Error struct {
	Error string `json:"error"`
}
