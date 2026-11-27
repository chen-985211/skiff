package contract_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

func TestI18nBrowserExtension(t *testing.T) {
	root := filepath.Join(i18nRepositoryRoot(), "extensions", "chromium")
	read := func(name string) []byte {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	catalogs := map[string]map[string]struct{ Message string }{}
	for _, locale := range []string{"zh_CN", "en", "zh_TW", "ja"} {
		var entries map[string]struct{ Message string }
		if err := json.Unmarshal(read(filepath.Join("_locales", locale, "messages.json")), &entries); err != nil {
			t.Fatal(err)
		}
		catalogs[locale] = entries
	}
	base := catalogs["zh_CN"]
	for locale, entries := range catalogs {
		if len(entries) != len(base) {
			t.Errorf("%s has %d keys, want %d", locale, len(entries), len(base))
		}
		for key := range base {
			if entries[key].Message == "" {
				t.Errorf("%s missing %s", locale, key)
			}
		}
	}
	for _, file := range []string{"send.html", "manifest.json"} {
		for _, m := range regexp.MustCompile(`(?:data-(?:msg|label|placeholder)="|__MSG_)([A-Za-z]+)`).FindAllSubmatch(read(file), -1) {
			if base[string(m[1])].Message == "" {
				t.Errorf("%s uses unknown key %s", file, m[1])
			}
		}
	}
}
