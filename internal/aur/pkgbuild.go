package aur

import (
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

var pkgbuildClient = &http.Client{Timeout: 20 * time.Second}

// parallelCmd matches a build tool used as its own word. makepkg does not match make.
var parallelCmd = regexp.MustCompile(`(^|[^A-Za-z0-9_])(cmake|meson|ninja|cargo|make|go)([^A-Za-z0-9_]|$)`)

// ParallelPackage reports whether the AUR PKGBUILD for base runs a parallel build.
// A failed fetch counts as parallel so a big package is not stuck on one core.
func ParallelPackage(base string) bool {
	text, err := fetchPKGBUILD(base)
	if err != nil || strings.TrimSpace(text) == "" {
		return true
	}
	return ParallelBuild(text)
}

func fetchPKGBUILD(base string) (string, error) {
	u := "https://aur.archlinux.org/cgit/aur.git/plain/PKGBUILD?h=" + url.QueryEscape(base)
	res, err := pkgbuildClient.Get(u)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return "", errStatus(res.Status)
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return "", err
	}
	return string(body), nil
}

type errStatus string

func (e errStatus) Error() string { return string(e) }

// ParallelBuild reports whether any build() body invokes a parallel build system.
// A PKGBUILD with no build() function is serial.
func ParallelBuild(pkgbuild string) bool {
	body := buildBodies(pkgbuild)
	if strings.TrimSpace(body) == "" {
		return false
	}
	return parallelCmd.MatchString(body)
}

func buildBodies(src string) string {
	var b strings.Builder
	rest := src
	for {
		i := indexBuildFunc(rest)
		if i < 0 {
			break
		}
		rest = rest[i:]
		brace := strings.Index(rest, "{")
		if brace < 0 {
			break
		}
		body, next := scanBrace(rest[brace:])
		b.WriteString(body)
		b.WriteByte('\n')
		if next == "" {
			break
		}
		rest = next
	}
	return b.String()
}

func indexBuildFunc(s string) int {
	for i := 0; i < len(s); i++ {
		if !strings.HasPrefix(s[i:], "build") {
			continue
		}
		if i > 0 && isIdent(s[i-1]) {
			continue
		}
		j := i + len("build")
		if j < len(s) && isIdent(s[j]) {
			continue
		}
		for j < len(s) && (s[j] == ' ' || s[j] == '\t' || s[j] == '\n') {
			j++
		}
		if j < len(s) && s[j] == '(' {
			return i
		}
	}
	return -1
}

func isIdent(c byte) bool {
	return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}

// scanBrace returns the inside of a brace group. s begins with '{'.
func scanBrace(s string) (body, rest string) {
	depth := 0
	var quote byte
	escape := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			if escape {
				escape = false
				continue
			}
			if c == '\\' && quote != '\'' {
				escape = true
				continue
			}
			if c == quote {
				quote = 0
			}
			continue
		}
		if c == '\'' || c == '"' {
			quote = c
			continue
		}
		if c == '{' {
			depth++
			continue
		}
		if c == '}' {
			depth--
			if depth == 0 {
				return s[1:i], s[i+1:]
			}
		}
	}
	return s, ""
}
