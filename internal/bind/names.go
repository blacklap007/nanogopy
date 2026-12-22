package bind

import (
	"go/ast"
	"strings"
	"unicode"
)

var pyKeywords = map[string]bool{
	"False": true, "None": true, "True": true, "and": true, "as": true, "assert": true, "async": true,
	"await": true, "break": true, "class": true, "continue": true, "def": true, "del": true, "elif": true,
	"else": true, "except": true, "finally": true, "for": true, "from": true, "global": true, "if": true,
	"import": true, "in": true, "is": true, "lambda": true, "nonlocal": true, "not": true, "or": true,
	"pass": true, "raise": true, "return": true, "try": true, "while": true, "with": true, "yield": true,
}

func safe(name string) string {
	if pyKeywords[name] {
		return name + "_"
	}
	return name
}

// snake converts a Go identifier to snake_case, keeping acronyms together:
// ParseHTTPRequest -> parse_http_request, UserIDs -> user_ids.
func snake(s string) string {
	r := []rune(s)
	var b strings.Builder
	for i, c := range r {
		if i > 0 && unicode.IsUpper(c) && r[i-1] != '_' {
			prevUpper := unicode.IsUpper(r[i-1])
			startsWord := i+1 < len(r) && unicode.IsLower(r[i+1]) && !pluralAt(r, i+1)
			if !prevUpper || startsWord {
				b.WriteByte('_')
			}
		}
		b.WriteRune(unicode.ToLower(c))
	}
	return b.String()
}

// pluralAt reports whether r[i] is the plural "s" of an acronym, as in URLs.
func pluralAt(r []rune, i int) bool {
	return r[i] == 's' && i >= 2 && unicode.IsUpper(r[i-2]) && (i+1 == len(r) || unicode.IsUpper(r[i+1]))
}

// binaryOps are special methods that must return NotImplemented for operand
// types they do not support.
var binaryOps = func() map[string]bool {
	m := map[string]bool{}
	for _, op := range []string{"eq", "ne", "lt", "le", "gt", "ge"} {
		m["__"+op+"__"] = true
	}
	for _, op := range []string{"add", "sub", "mul", "matmul", "truediv", "floordiv", "mod", "divmod", "pow",
		"lshift", "rshift", "and", "xor", "or"} {
		m["__"+op+"__"], m["__r"+op+"__"], m["__i"+op+"__"] = true, true, true
	}
	return m
}()

func isPyIdent(s string) bool {
	for i, c := range s {
		if c != '_' && !unicode.IsLetter(c) && (i == 0 || !unicode.IsDigit(c)) {
			return false
		}
	}
	return s != "" && !pyKeywords[s]
}

// directives returns the "//py:key value" lines of the comment groups.
func directives(groups ...*ast.CommentGroup) map[string]string {
	m := map[string]string{}
	for _, g := range groups {
		if g == nil {
			continue
		}
		for _, c := range g.List {
			rest, ok := strings.CutPrefix(c.Text, "//py:")
			if !ok {
				continue
			}
			key, val, _ := strings.Cut(rest, " ")
			val = strings.TrimSpace(val)
			if old, dup := m[key]; dup {
				if key == "default" {
					val = old + "," + val
				} else {
					val = old + " " + val
				}
			}
			m[key] = val
		}
	}
	return m
}

// splitTop splits s on sep outside quotes and brackets.
func splitTop(s string, sep byte) []string {
	var out []string
	depth, start := 0, 0
	var quote byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote != 0:
			if c == '\\' {
				i++
			} else if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == '(' || c == '[' || c == '{':
			depth++
		case c == ')' || c == ']' || c == '}':
			depth--
		case c == sep && depth == 0:
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	return append(out, s[start:])
}
