package aria2

import (
	"bytes"
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
	"golang.org/x/net/html/charset"
	"skiff/internal/contexts/transfer/application"
)

// ReadAttachments uses the configured HTTP transport without contacting aria2.
// It reads the page and its GitHub release asset list when present. Individual
// files are requested only after the user selects them.
func ReadAttachments(ctx context.Context, source string, network application.NetworkSettings) ([]application.Attachment, error) {
	doc, page, err := readHTML(ctx, source, network)
	if err != nil {
		return nil, err
	}
	release := githubReleaseFor(page)
	if release != nil {
		if list := release.assetList(doc, page); list != nil {
			doc, page, err = readHTML(ctx, list.String(), network)
			if err != nil {
				return nil, err
			}
		}
	}
	return pageAttachments(doc, page, release), nil
}
func readHTML(ctx context.Context, source string, network application.NetworkSettings) (*html.Node, *url.URL, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, source, nil)
	if err != nil {
		return nil, nil, application.ErrAttachmentPageURL
	}
	req.Header.Set("Accept", "text/html, application/xhtml+xml")
	resp, err := sourceClient(application.TransferSpec{Network: network}).Do(req)
	if err != nil {
		if errors.Is(err, application.ErrTooManyRedirects) {
			return nil, nil, application.ErrTooManyRedirects
		}
		return nil, nil, application.Wrap(application.ErrAttachmentPageRead, err)
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusNotFound, http.StatusGone:
		return nil, nil, application.ErrDownloadNotFound
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, nil, application.ErrDownloadAuthorization
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, nil, application.ErrAttachmentPageRead
	}
	contentType := resp.Header.Get("Content-Type")
	kind, _, _ := mime.ParseMediaType(contentType)
	if kind != "" && kind != "text/html" && kind != "application/xhtml+xml" {
		return nil, nil, application.ErrAttachmentPageType
	}
	const maxPageBytes = 4 << 20
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxPageBytes+1))
	if err != nil {
		return nil, nil, application.Wrap(application.ErrAttachmentPageRead, err)
	}
	if len(body) > maxPageBytes {
		return nil, nil, application.ErrAttachmentPageSize
	}
	if kind == "" && !strings.HasPrefix(http.DetectContentType(body), "text/html") {
		return nil, nil, application.ErrAttachmentPageType
	}
	decoded, err := charset.NewReader(bytes.NewReader(body), contentType)
	if err != nil {
		return nil, nil, application.Wrap(application.ErrAttachmentPageRead, err)
	}
	doc, err := html.Parse(decoded)
	if err != nil {
		return nil, nil, application.Wrap(application.ErrAttachmentPageRead, err)
	}
	return doc, resp.Request.URL, nil
}

func pageBase(doc *html.Node, page *url.URL) *url.URL {
	base := page
	for n := range doc.Descendants() {
		if n.DataAtom == atom.Base {
			if href, ok := attribute(n, "href"); ok {
				if u := resolveAttachmentURL(page, href); u != nil {
					base = u
				}
				break
			}
		}
	}
	return base
}
func pageAttachments(doc *html.Node, page *url.URL, release *githubRelease) []application.Attachment {
	base := pageBase(doc, page)
	var files []application.Attachment
	indexes := make(map[string]int)
	for n := range doc.Descendants() {
		if n.DataAtom != atom.A {
			continue
		}
		href, _ := attribute(n, "href")
		u := resolveAttachmentURL(base, href)
		if u == nil || (release != nil && !release.isAsset(u)) {
			continue
		}
		filename, kind := attachmentName(n, u, release != nil)
		if filename == "" {
			continue
		}
		address := u.String()
		if i, ok := indexes[address]; ok {
			files[i].Occurrences++
			continue
		}
		title := anchorTitle(n)
		if title == "" {
			title = filename
		}
		indexes[address] = len(files)
		nameHint, _ := attribute(n, "download")
		files = append(files, application.Attachment{URL: address, Title: title, Filename: filename, Type: kind, Occurrences: 1, HasDownloadName: nameHint != ""})
	}
	return files
}

func resolveAttachmentURL(base *url.URL, href string) *url.URL {
	href = strings.TrimSpace(href)
	if href == "" || strings.HasPrefix(href, "#") {
		return nil
	}
	u, err := base.Parse(href)
	if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return nil
	}
	u.Fragment, u.RawFragment = "", ""
	return u
}

func anchorTitle(n *html.Node) string {
	var b strings.Builder
	for child := range n.Descendants() {
		switch {
		case child.Type == html.TextNode:
			b.WriteString(child.Data)
		case child.DataAtom == atom.Img:
			alt, _ := attribute(child, "alt")
			b.WriteString(alt)
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

func attachmentName(n *html.Node, u *url.URL, knownFile bool) (string, string) {
	suggested, download := attribute(n, "download")
	name := path.Base(u.Path)
	if suggested != "" {
		name = path.Base(strings.ReplaceAll(suggested, "\\", "/"))
	}
	if name == "." || name == "/" || name == "" {
		name = u.Hostname()
	}
	ext := strings.ToLower(path.Ext(name))
	media, _ := attribute(n, "type")
	media, _, _ = mime.ParseMediaType(media)
	if media == "text/html" || media == "application/xhtml+xml" {
		media = ""
	}
	if !knownFile && !download && media == "" {
		if strings.HasSuffix(u.Path, "/") {
			return "", ""
		}
		// These suffixes usually identify web pages or handlers, not files.
		switch ext {
		case "", ".", ".html", ".htm", ".xhtml", ".shtml", ".php", ".asp", ".aspx", ".jsp", ".do", ".cgi", ".cfm":
			return "", ""
		}
	}
	if media != "" && (ext == "" || mime.TypeByExtension(ext) == "") {
		if extensions, _ := mime.ExtensionsByType(media); len(extensions) > 0 {
			ext = extensions[0]
		}
	}
	return name, strings.ToUpper(strings.TrimPrefix(ext, "."))
}

func attribute(n *html.Node, key string) (string, bool) {
	for _, a := range n.Attr {
		if a.Namespace == "" && a.Key == key {
			return a.Val, true
		}
	}
	return "", false
}
