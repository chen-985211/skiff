package aria2

import (
	"fmt"
	"os"
	"skiff/internal/contexts/transfer/application"
	"strings"
)

// Reserve a common stem for a movie and its sidecars, including files awaiting
// their first engine slot and files that already exist in the chosen folder.
func mediaOutputNames(entries []os.DirEntry, candidates []application.OutputCandidate) map[string]string {
	occupied := map[string]bool{}
	for _, e := range entries {
		occupied[strings.ToLower(e.Name())] = true
	}
	groups := map[string][]application.OutputCandidate{}
	var order []string
	for _, c := range candidates {
		if c.ID == "" {
			occupied[strings.ToLower(c.Name)] = true
			continue
		}
		if groups[c.Group] == nil {
			order = append(order, c.Group)
		}
		groups[c.Group] = append(groups[c.Group], c)
	}
	result := make(map[string]string, len(candidates))
	for _, key := range order {
		members := groups[key]
		for n := 0; ; n++ {
			stem := members[0].Stem
			if n > 0 {
				stem = fmt.Sprintf("%s.%d", stem, n)
			}
			free := true
			for _, c := range members {
				name := strings.ToLower(stem + strings.TrimPrefix(c.Name, c.Stem))
				if occupied[name] || occupied[name+".aria2"] {
					free = false
					break
				}
			}
			if !free {
				continue
			}
			for _, c := range members {
				name := stem + strings.TrimPrefix(c.Name, c.Stem)
				result[c.ID] = name
				occupied[strings.ToLower(name)] = true
			}
			break
		}
	}
	return result
}
