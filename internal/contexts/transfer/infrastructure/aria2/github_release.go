package aria2

import (
	"net/url"
	"strings"

	"golang.org/x/net/html"
	"skiff/internal/contexts/transfer/application"
)

type githubRelease struct {
	origin, owner, repo, tag string
}

func githubReleaseFor(page *url.URL) *githubRelease {
	if !strings.EqualFold(page.Hostname(), "github.com") {
		return nil
	}
	parts := strings.SplitN(strings.Trim(page.Path, "/"), "/", 5)
	if len(parts) != 5 || parts[0] == "" || parts[1] == "" || parts[2] != "releases" {
		return nil
	}
	switch parts[3] {
	case "tag", "expanded_assets":
		return &githubRelease{origin: application.HTTPOrigin(page), owner: parts[0], repo: parts[1], tag: parts[4]}
	}
	return nil
}

func (r githubRelease) repositoryPath(u *url.URL) string {
	if u == nil || application.HTTPOrigin(u) != r.origin {
		return ""
	}
	parts := strings.SplitN(strings.TrimPrefix(u.Path, "/"), "/", 3)
	if len(parts) != 3 || !strings.EqualFold(parts[0], r.owner) || !strings.EqualFold(parts[1], r.repo) {
		return ""
	}
	return parts[2]
}

// GitHub also embeds the tag picker as a fragment on the release page.
func (r githubRelease) assetList(doc *html.Node, page *url.URL) *url.URL {
	base := pageBase(doc, page)
	for n := range doc.Descendants() {
		if n.Type != html.ElementNode || n.Data != "include-fragment" {
			continue
		}
		src, _ := attribute(n, "src")
		u := resolveAttachmentURL(base, src)
		if r.repositoryPath(u) == "releases/expanded_assets/"+r.tag {
			return u
		}
	}
	return nil
}

func (r githubRelease) isAsset(u *url.URL) bool {
	p := r.repositoryPath(u)
	if name, ok := strings.CutPrefix(p, "releases/download/"+r.tag+"/"); ok {
		return name != "" && !strings.Contains(name, "/")
	}
	archive := "archive/refs/tags/" + r.tag
	return p == archive+".zip" || p == archive+".tar.gz"
}
