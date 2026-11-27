// Package browserbridge accepts explicit submissions from a paired local browser extension.
package browserbridge

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"io"
	"mime"
	"net"
	"net/http"
	"regexp"

	"skiff/internal/contexts/transfer/application"
)

type Submit func(context.Context, application.BrowserLink) application.BrowserReceipt

var extensionOrigin = regexp.MustCompile(`^chrome-extension://[a-p]{32}$`)
var noncePattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

func Handler(key string, submit Submit) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.Host)
		if err != nil || host != "127.0.0.1" || !extensionOrigin.MatchString(r.Header.Get("Origin")) {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if media != "application/json" {
			w.WriteHeader(http.StatusUnsupportedMediaType)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/verify":
			var challenge struct {
				Nonce string `json:"nonce"`
			}
			if !decode(w, r, &challenge) || !noncePattern.MatchString(challenge.Nonce) {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			proof := hmac.New(sha256.New, []byte(key))
			proof.Write([]byte(challenge.Nonce))
			_ = json.NewEncoder(w).Encode(map[string]string{"proof": hex.EncodeToString(proof.Sum(nil))})
		case "/v1/link":
			if key == "" || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+key)) != 1 {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			var link application.BrowserLink
			if !decode(w, r, &link) {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(submit(r.Context(), link))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
}
func decode(w http.ResponseWriter, r *http.Request, dest any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	dec.DisallowUnknownFields()
	return dec.Decode(dest) == nil && dec.Decode(new(any)) == io.EOF
}
