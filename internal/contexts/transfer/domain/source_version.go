package domain

import (
	"net/url"
	"slices"
	"strings"
)

// SourceVersion identifies the representation selected by the original HTTP request.
type SourceVersion struct {
	Resource, ETag, LastModified string
	Length                       int64 `json:",omitempty"` // Full file size from the data response. Zero means unknown.
	ConditionalETag              bool  `json:",omitempty"` // If-Match succeeded but the response omitted the tag.
}

func (v SourceVersion) Verified() bool { return v.ETag != "" || v.LastModified != "" }

func (v SourceVersion) Changed(other SourceVersion) bool {
	return v.ETag != "" && other.ETag != "" && v.ETag != other.ETag ||
		v.LastModified != "" && other.LastModified != "" && v.LastModified != other.LastModified
}

// IsStrongETag checks the quoted opaque tag grammar from RFC 9110 §8.8.3.
func IsStrongETag(tag string) bool {
	if len(tag) < 2 || tag[0] != '"' || tag[len(tag)-1] != '"' {
		return false
	}
	for i := 1; i < len(tag)-1; i++ {
		if tag[i] < 0x21 || tag[i] == '"' || tag[i] == 0x7f {
			return false
		}
	}
	return true
}

// CheckResume compares a checkpoint with an incoming file response before accepting bytes.
// A rotated credential is usable only with the same strong ETag and known full length.
func (v SourceVersion) CheckResume(next SourceVersion) error {
	if v.Changed(next) || v.Length > 0 && next.Length > 0 && v.Length != next.Length {
		return ErrorCode(SourceChanged)
	}
	if v.Resource == next.Resource {
		return nil
	}
	family, object := signedResource(v.Resource)
	nextFamily, nextObject := signedResource(next.Resource)
	if family == "" || family != nextFamily || object != nextObject {
		return ErrorCode(SourceChanged)
	}
	if v.ConditionalETag || next.ConditionalETag || !IsStrongETag(v.ETag) || v.ETag != next.ETag || v.Length <= 0 || next.Length <= 0 {
		return ErrorCode(CheckpointUnverified)
	}
	return nil
}

// Only credentials and their validity windows can rotate. Object selectors,
// response options and unrecognized query fields retain their exact wire form.
var signatureFields = map[string][]string{
	"X-Amz-Signature":  {"X-Amz-Credential", "X-Amz-Date", "X-Amz-Expires", "X-Amz-Security-Token"},
	"X-Goog-Signature": {"X-Goog-Credential", "X-Goog-Date", "X-Goog-Expires"},
	"sig":              {"st", "se", "skoid", "sktid", "skt", "ske"},
}

func signedResource(raw string) (family, object string) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", ""
	}
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return "", ""
	}
	for key := range signatureFields {
		values, found := query[key]
		if !found || key == "sig" && (query.Get("sv") == "" || query.Get("sr") == "") {
			continue
		}
		if family != "" || len(values) != 1 || values[0] == "" {
			return "", ""
		}
		family = key
	}
	if family == "" {
		return "", ""
	}
	host := strings.ToLower(u.Hostname())
	githubSAS := family == "sig" && (host == "release-assets.githubusercontent.com" || host == "objects.githubusercontent.com")
	var retained []string
	for field := range strings.SplitSeq(u.RawQuery, "&") {
		if field == "" {
			return "", ""
		}
		key, _, _ := strings.Cut(field, "=")
		if key == family || slices.Contains(signatureFields[family], key) || githubSAS && key == "jwt" {
			continue
		}
		retained = append(retained, field)
	}
	u.RawQuery = strings.Join(retained, "&")
	return family, u.String()
}
