package application

import (
	"net/url"
	"path"

	"skiff/internal/contexts/transfer/domain"
)

// Recent links retain the original reusable address even after its task is removed.
type RecentLink struct {
	TaskID, URL, Name string
}

type RecentLinks [5]RecentLink

func (links *RecentLinks) remember(r domain.Record, name string) {
	if r.TorrentHash != "" || r.SubtitleFor != "" {
		return
	}
	source := r.URL
	if r.Media != nil {
		source = r.Media.SourcePage
	} else if r.MediaPage != "" {
		source = r.MediaPage
	}
	u, err := url.Parse(source)
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https" && u.Scheme != "ftp") {
		return
	}
	if u.User != nil {
		u.User = nil
		source = u.String()
	}
	if name == "" {
		name = path.Base(u.Path)
		if name == "." || name == "/" {
			name = u.Hostname()
		}
	}
	end := len(links) - 1
	for i, entry := range links {
		if entry.URL == source || entry.URL == "" {
			end = i
			break
		}
	}
	copy(links[1:end+1], links[:end])
	links[0] = RecentLink{TaskID: r.ID, URL: source, Name: name}
}
