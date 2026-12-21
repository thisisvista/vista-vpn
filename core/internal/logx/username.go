package logx

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
)

const hiddenUser = "****"

var userMask = sync.OnceValue(func() *strings.Replacer {
	var names []string
	if home, err := os.UserHomeDir(); err == nil {
		names = append(names, filepath.Base(home))
	}
	names = append(names, os.Getenv("USERNAME"), os.Getenv("USER"))
	return newUserMask(names)
})

func newUserMask(names []string) *strings.Replacer {
	var pairs []string
	seen := map[string]bool{}
	for _, name := range names {
		if len(name) < 2 || name == ".." || seen[name] {
			continue
		}
		seen[name] = true
		for _, parent := range []string{"\\Users\\", "/Users/", "/home/", "\\users\\"} {
			pairs = append(pairs, parent+name, parent+hiddenUser)
		}
	}
	return strings.NewReplacer(pairs...)
}

func hideUserName(s string) string {
	return userMask().Replace(s)
}
