// SPDX-License-Identifier: MIT

package tmcgen

import (
	"fmt"
	"go/token"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// goName returns the exported Go name for a name of the PLC: ST_Motor is STMotor, and
// Main.bOn is MainBOn, and _bOn is XBOn. Only what Go needs is changed: no prefix is guessed away.
func goName(name string) string {
	var b strings.Builder
	if strings.HasPrefix(name, "_") {
		b.WriteByte('X') // _bOn is often there beside bOn
	}
	start := true
	last := rune(0)
	for _, r := range name {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) || r == utf8.RuneError {
			start = true
			continue
		}
		if start {
			if unicode.IsDigit(last) && unicode.IsDigit(r) {
				b.WriteByte('_') // a1_2 is not a12
			}
			r = unicode.ToUpper(r)
		}
		if b.Len() == 0 && !unicode.IsUpper(r) {
			b.WriteByte('X') // a digit, or a letter of a script without upper case
		}
		b.WriteRune(r)
		start, last = false, r
	}
	if b.Len() == 0 {
		return "X"
	}
	return b.String()
}

// scope has the names of a package or of a struct.
type scope struct {
	where string // in the errors
	names map[string]string
}

// name returns the Go name for what the PLC calls plc, which full names in options and
// errors. Two that become the same are an error.
func (g *generator) name(s scope, plc, full string) (string, error) {
	out, renamed := g.rename[strings.ToUpper(full)]
	if renamed {
		g.used[strings.ToUpper(full)] = true
	} else {
		out = goName(plc)
	}
	if other, twice := s.names[out]; twice {
		return "", fmt.Errorf("%w: %s and %s are both %s in %s: rename one", ErrName, quoted(other), quoted(full), out, s.where)
	}
	s.names[out] = full
	return out, nil
}

func (g *generator) renames(names map[string]string) error {
	g.rename, g.used = map[string]string{}, map[string]bool{}
	for from, to := range names {
		if !token.IsIdentifier(to) || !token.IsExported(to) {
			return fmt.Errorf("%w: %s for %s is not an exported name of Go", ErrName, quoted(to), quoted(from))
		}
		if _, twice := g.rename[strings.ToUpper(from)]; twice {
			return fmt.Errorf("%w: %s is renamed twice", ErrName, quoted(from))
		}
		g.rename[strings.ToUpper(from)] = to
	}
	return nil
}

// quoted returns a name of the PLC for a comment or an error: as it is, unless it has
// something that would end the line or that nobody can see.
func quoted(name string) string {
	const most = 200
	if len(name) > most {
		name = strings.ToValidUTF8(name[:most], "") + "…"
	}
	if name == "" || strings.ContainsFunc(name, func(r rune) bool { return !unicode.IsPrint(r) }) {
		return strconv.Quote(name)
	}
	return name
}
