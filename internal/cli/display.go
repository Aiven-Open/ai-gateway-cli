// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package cli

import (
	"fmt"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/aiven-open/ai-gateway-cli/internal/creds"
	"github.com/aiven-open/ai-gateway-cli/internal/gateway"
	"github.com/aiven-open/ai-gateway-cli/internal/harness"
	"github.com/aiven-open/ai-gateway-cli/internal/harness/claude"
	"github.com/aiven-open/ai-gateway-cli/internal/harness/copilot"
	"github.com/aiven-open/ai-gateway-cli/internal/harness/hermes"
	"github.com/aiven-open/ai-gateway-cli/internal/harness/omp"
	"github.com/aiven-open/ai-gateway-cli/internal/harness/opencode"
	"github.com/aiven-open/ai-gateway-cli/internal/harness/pi"
	"github.com/aiven-open/ai-gateway-cli/internal/models"
	"github.com/aiven-open/ai-gateway-cli/internal/redact"
)

var (
	// multiFields are TOML multi-line strings: a basic one ends at the first unescaped """, a literal one at '''.
	multiFields = []*regexp.Regexp{
		regexp.MustCompile(
			`(?is)(` + redact.Name + `["']?\s*=\s*)(""")((?:[^"\\]|\\.|"{1,2}(?:[^"\\]|\\.))*)(""")`,
		),
		regexp.MustCompile(`(?is)(` + redact.Name + `["']?\s*=\s*)(''')(.*?)(''')`),
	}
	secretField = regexp.MustCompile(
		`(?i)(` + redact.Name + `["']?\s*[:=]\s*)("(?:[^"\\\n]|\\.)*"|'[^'\n]*')`,
	)
	numberField = regexp.MustCompile(
		`(?i)(` + redact.Name + `["']?\s*[:=][ \t]*)([+-]?\.?\d[^\s,\]}#/]*)`,
	)
	listField    = regexp.MustCompile(`(?i)(` + redact.Name + `["']?\s*[:=]\s*)[\[{]`)
	placeholder  = regexp.MustCompile(`<redacted (\d+)>`)
	blockComment = regexp.MustCompile(`(?s)((?:^|\s)/\*)((?:[^*]|\*+[^*/])*)(\*+/)`)
	credWord     = regexp.MustCompile(`(?i)` + redact.Word)
	comment      = regexp.MustCompile(`(?im)((?:^|\s)(?://|#|/\*|\*)[ \t]?)(.*` + redact.Word + `.*)$`)
	userinfo     = regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://)([^/\s"'@]+)@`)
)

// launcherForms match what aiven-ai-gateway writes into credential fields for any gateway; each names where the key
// is. They are built from one gateway's forms, with its key file widened to any key file name creds can give.
var launcherForms = func() []*regexp.Regexp {
	const origin = "https://gateway.invalid"
	_, args := creds.Command(origin, runtime.GOOS)
	rel := regexp.QuoteMeta(creds.File) + "|" + regexp.QuoteMeta(creds.Dir) + "/[a-z0-9.-]+"
	var forms []*regexp.Regexp
	helpers := []string{
		pi.APIKey(origin), omp.APIKey(origin), opencode.APIKey(origin),
		copilot.APIKey(origin), hermes.APIKey(origin), claude.APIKeyHelper(origin), args[len(args)-1],
	}
	for _, v := range helpers {
		quoted := strings.ReplaceAll(
			regexp.QuoteMeta(v),
			regexp.QuoteMeta(creds.Rel(origin)),
			"(?:"+rel+")",
		)
		forms = append(forms, regexp.MustCompile("^"+quoted+"$"))
	}
	return forms
}()

// launcherValue reports whether v is a value aiven-ai-gateway writes into a credential field.
func launcherValue(v string) bool {
	return v == creds.EnvVar ||
		slices.ContainsFunc(launcherForms, func(re *regexp.Regexp) bool { return re.MatchString(v) })
}

// shown renders both sides of a config change for its preview. A user's config can hold keys of their own, which a
// diff would print as context or removed lines, so they are redacted on both sides. Each hidden value is numbered
// per file, so a changed one still shows as a changed line. In a file listing every gateway model, the aiven
// provider's list collapses to one summary line; the rest of the file is diffed in full. It collapses after the YAML
// pass, which parses the text and would read a summary line as a value or reject it.
func shown(f harness.File, base []byte, table []models.Model) (string, string) {
	old, data := string(base), string(f.Data)
	r := newRedactor(f.Reference, old, data)
	r.toml = filepath.Ext(f.Path) == ".toml"
	collapse := collapseModels
	if ext := filepath.Ext(f.Path); ext == ".yml" || ext == ".yaml" {
		// Both sides are recorded before either is rendered; a side that does not parse renders as unavailable.
		_, _ = r.yamlRecord(old), r.yamlRecord(data)
		old, data, collapse = r.yaml(old), r.yaml(data), collapseYAMLModels
	}
	if f.Models {
		block, collapsed := collapse(data, "["+modelNames(table, 2)+"]")
		data = collapsed
		if same, kept := collapse(old, "["+modelNames(table, 2)+"]"); same == block {
			old = kept
		} else {
			_, old = collapse(old, "[the previous model list]")
		}
	}
	// The first pass only records every hidden value of both sides, so that the second can hide a token count equal
	// to one of them wherever it stands.
	r.redact(old)
	r.redact(data)
	return r.redact(old), r.redact(data)
}

// collapseModels replaces the aiven provider's "models" list with summary when it is laid out as harness.JSON writes
// it, and returns the lines it replaced. A list in any other layout is left in full.
func collapseModels(text, summary string) (string, string) {
	lines := strings.SplitAfter(text, "\n")
	parent := ""
	for i, l := range lines {
		if len(l) > 2 && l[:2] == "  " && l[2] != ' ' {
			parent = strings.TrimSpace(l)
		}
		// Only pi's providers.aiven and OpenCode's provider.aiven hold the gateway models.
		if strings.TrimSuffix(l, "\n") != `    "aiven": {` ||
			parent != `"providers": {` && parent != `"provider": {` {
			continue
		}
		in := "      "
		for j := i + 1; j < len(lines) && strings.HasPrefix(lines[j], in); j++ {
			head := strings.TrimSuffix(lines[j], "\n")
			if head != in+`"models": [` && head != in+`"models": {` {
				continue
			}
			for k := j + 1; k < len(lines) && strings.HasPrefix(lines[k], in); k++ {
				switch end := strings.TrimSuffix(lines[k], "\n")[len(in):]; end {
				case "]", "],", "}", "},":
					block := strings.Join(lines[j:k+1], "")
					before, after := strings.Join(lines[:j], ""), strings.Join(lines[k+1:], "")
					return block, before + in + `"models": ` + summary + end[1:] + "\n" + after
				}
			}
		}
	}
	return collapseTopLevelModels(text, summary)
}

// collapseTopLevelModels replaces Copilot providers.json's Aiven model entries with summary while keeping the user's
// other provider models in full. It only handles the layout harness.JSON writes.
func collapseTopLevelModels(text, summary string) (string, string) {
	lines := strings.SplitAfter(text, "\n")
	for i, l := range lines {
		if strings.TrimSuffix(l, "\n") != `  "models": [` {
			continue
		}
		end := -1
		for k := i + 1; k < len(lines); k++ {
			switch strings.TrimSuffix(lines[k], "\n") {
			case "  ]", "  ],":
				end = k
			}
			if end >= 0 {
				break
			}
		}
		if end < 0 {
			continue
		}
		type entry struct {
			start, end int
			aiven      bool
		}
		var entries []entry
		for k := i + 1; k < end; {
			if strings.TrimSuffix(lines[k], "\n") != "    {" {
				return "", text
			}
			close := -1
			for j := k + 1; j < end; j++ {
				switch strings.TrimSuffix(lines[j], "\n") {
				case "    }", "    },":
					close = j
				}
				if close >= 0 {
					break
				}
			}
			if close < 0 {
				return "", text
			}
			aiven := false
			for j := k; j <= close; j++ {
				switch strings.TrimSpace(lines[j]) {
				case `"provider": "aiven",`, `"provider": "aiven"`:
					aiven = true
				}
			}
			entries = append(entries, entry{k, close, aiven})
			k = close + 1
		}
		hasAiven := false
		for _, e := range entries {
			hasAiven = hasAiven || e.aiven
		}
		if !hasAiven {
			return "", text
		}
		var b strings.Builder
		b.WriteString(strings.Join(lines[:i+1], ""))
		var kept []string
		for _, e := range entries {
			if !e.aiven {
				kept = append(kept, strings.Join(lines[e.start:e.end+1], ""))
			}
		}
		for index, chunk := range kept {
			if index == len(kept)-1 {
				chunk = strings.TrimSuffix(chunk, ",\n") + "\n"
			}
			b.WriteString(chunk)
		}
		b.WriteString("    " + summary + "\n")
		b.WriteString(strings.Join(lines[end:], ""))
		return strings.Join(lines[i:end+1], ""), b.String()
	}
	return "", text
}

// collapseYAMLModels is collapseModels for OMP's providers.aiven, laid out as its models file is written: mappings
// indented by two and the list's items at the indent of its key. Blank and comment lines between items belong to the
// list; those after its last item stay.
func collapseYAMLModels(text, summary string) (string, string) {
	lines := strings.SplitAfter(text, "\n")
	top, parent := "", ""
	for i, l := range lines {
		head := strings.TrimSuffix(l, "\n")
		switch {
		case head != "" && head[0] != ' ' && head[0] != '#':
			top, parent = head, ""
		case len(head) > 2 && head[:2] == "  " && head[2] != ' ' && head[2] != '#':
			parent = head
		}
		if head != "    models:" || top != "providers:" || parent != "  aiven:" {
			continue
		}
		end := i
		for k := i + 1; k < len(lines); k++ {
			next := strings.TrimSuffix(lines[k], "\n")
			if strings.HasPrefix(next, "    - ") ||
				strings.HasPrefix(next, "      ") && strings.TrimSpace(next) != "" {
				end = k
			} else if strings.TrimSpace(next) != "" &&
				!strings.HasPrefix(next, "    #") {
				break
			}
		}
		if end == i {
			return "", text
		}
		block := strings.Join(lines[i:end+1], "")
		before, after := strings.Join(lines[:i], ""), strings.Join(lines[end+1:], "")
		return block, before + "    models: " + summary + "\n" + after
	}
	return "", text
}

// redactor numbers the values it hides, so equal values on both sides of a diff get the same placeholder.
// reference is the file's harness.File.Reference. Until redact returns, a placeholder starts with marker, which the
// texts do not contain, so a later pass can tell its own placeholders from a value that only reads like one.
type redactor struct {
	seen      map[string]int
	reference func(field, value string) bool
	marker    string
	// taken holds the numbers of placeholders the texts already contain, which new ones skip.
	taken map[int]bool
	last  *int
	// toml marks a TOML file, whose [table] headers name the field every key-value below them sits in.
	toml bool
}

// newRedactor returns a redactor for texts, the sides of one diff.
func newRedactor(reference func(field, value string) bool, texts ...string) redactor {
	r := redactor{
		seen:      map[string]int{},
		reference: reference,
		marker:    "\x00",
		taken:     map[int]bool{},
		last:      new(int),
	}
	for _, text := range texts {
		for strings.Contains(text, r.marker) {
			r.marker += "\x00"
		}
		for _, m := range placeholder.FindAllStringSubmatch(text, -1) {
			if n, err := strconv.Atoi(m[1]); err == nil {
				r.taken[n] = true
			}
		}
	}
	return r
}

func (r redactor) mask(v string) string {
	if r.seen[v] == 0 {
		for *r.last++; r.taken[*r.last]; *r.last++ {
		}
		r.seen[v] = *r.last
	}
	return fmt.Sprintf("%s<redacted %d>", r.marker, r.seen[v])
}

// hide masks v unless an earlier pass already replaced it with a placeholder.
func (r redactor) hide(v string) string { return r.hideAs(v, v) }

// hideAs is hide for raw, the text of a quoted value, numbered by value, what it decodes to. The same value in another
// spelling, such as a JSON string with an escaped character, then gets the same placeholder, and the selector check,
// which compares decoded values, sees that it was hidden.
func (r redactor) hideAs(raw, value string) string {
	if rest, ok := strings.CutPrefix(raw, r.marker); ok && placeholder.FindString(rest) == rest {
		return raw
	}
	return r.mask(value)
}

// unquoted is the value of body, a string's text between delim quotes: escapes decoded in a double-quoted string, as
// JSON and TOML basic strings write them, and the text itself otherwise or when it does not decode.
func unquoted(delim, body string) string {
	if delim == `"` {
		if u, err := strconv.Unquote(`"` + body + `"`); err == nil {
			return u
		}
	}
	return body
}

// redact hides what may be a credential: string and number values of fields named like one (TOML multi-line strings
// and the values inside a list or object too), comments that mention one, URL user info, and anything shaped like a
// known credential (redact.Token). A field can hold a key in any shape, spaces included, so only values whose meaning is fixed stay:
// empty ones, the values aiven-ai-gateway writes, and those the file's own syntax makes a reference, such as
// OpenCode's {env:NAME} in opencode.json. The same text in another tool's file is a literal value.
func (r redactor) redact(text string) string {
	if r.toml {
		text = r.tables(text)
	}
	for _, multiField := range multiFields {
		text = multiField.ReplaceAllStringFunc(text, func(m string) string {
			sub := multiField.FindStringSubmatch(m)
			return sub[1] + sub[2] + r.hide(sub[3]) + sub[4]
		})
	}
	text = replaceWhole(secretField, text, func(m string, whole bool) string {
		sub := secretField.FindStringSubmatch(m)
		quote, v := sub[2][:1], sub[2][1:len(sub[2])-1]
		if whole && r.keeps(sub[1], sub[2]) || !whole && r.listKeeps(sub[1], sub[2]) {
			return m
		}
		return sub[1] + quote + r.hideAs(v, unquoted(quote, v)) + quote
	})
	text = r.lists(text)
	text = replaceWhole(numberField, text, func(m string, whole bool) string {
		sub := numberField.FindStringSubmatch(m)
		if whole && r.seen[sub[2]] == 0 && redact.Count(strings.TrimRight(sub[1], "\"' \t:="), sub[2]) {
			return m
		}
		return sub[1] + r.hide(sub[2])
	})
	// Masking a comment can remove the end of a block comment, so containers are scanned first. A block comment that
	// mentions a credential is hidden up to its end, since the value can sit on a later line than the word.
	text = blockComment.ReplaceAllStringFunc(text, func(m string) string {
		sub := blockComment.FindStringSubmatch(m)
		if !credWord.MatchString(sub[2]) {
			return m
		}
		return sub[1] + r.blank(sub[2]) + sub[3]
	})
	text = comment.ReplaceAllStringFunc(text, func(m string) string {
		sub := comment.FindStringSubmatch(m)
		return sub[1] + r.hide(sub[2])
	})
	text = userinfo.ReplaceAllStringFunc(text, func(m string) string {
		sub := userinfo.FindStringSubmatch(m)
		return sub[1] + r.hide(sub[2]) + "@"
	})
	text = redact.MaskTokens(text, r.hide)
	text = strings.ReplaceAll(text, r.marker, "")
	return r.normalizeAndMaskLines(text)
}

// normalizeAndMaskLines strips CSI, control and bidi characters from each display line (preserving
// line boundaries and tabs) before running a final JWS and token-shape pass, so a credential split
// by control or bidi characters cannot be reconstructed when the terminal renderer displays the diff.
func (r redactor) normalizeAndMaskLines(text string) string {
	var b strings.Builder
	b.Grow(len(text))
	for line := range strings.Lines(text) {
		body, hasNL := strings.CutSuffix(line, "\n")
		body = redact.DisplayLine(body)
		body = redact.MaskTokens(body, r.hide)
		body = strings.ReplaceAll(body, r.marker, "")
		b.WriteString(body)
		if hasNL {
			b.WriteByte('\n')
		}
	}
	return b.String()
}

// lists hides the values and comments inside an array or object that a credential field holds, such as a TOML list
// of keys or a JSON object wrapping one. Names of fields inside it stay; an unclosed one is hidden to the end of text.
func (r redactor) lists(text string) string {
	var b strings.Builder
	for {
		loc := listField.FindStringSubmatchIndex(text)
		if loc == nil {
			return b.String() + text
		}
		field, start := text[loc[2]:loc[3]], loc[1]-1
		b.WriteString(text[:start])
		// "key: [" inside a string or comment is not a field; walking from there would pair later quotes wrongly.
		if quoted(b.String()) {
			b.WriteByte(text[start])
			text = text[start+1:]
			continue
		}
		text = text[start+r.container(&b, text[start:], 0, field, false):]
	}
}

// tableHeader is a TOML [table] or [[array]] header line, ending in LF or CRLF; its name is the first group.
var (
	tableHeader = regexp.MustCompile(
		`(?m)^[ \t]*\[\[?[ \t]*` +
			`((?:[^\[\]"'\r\n]|"(?:\\.|[^"\\\r\n])*"|'[^'\r\n]*')+?)` +
			`[ \t]*\]\]?[ \t]*(?:#[^\r\n]*)?\r?$`,
	)
	tomlQuotedSegment = regexp.MustCompile(`"(?:\\.|[^"\\\r\n])*"|'[^'\r\n]*'`)
)

func decodeTOMLTableName(raw string) string {
	unquoted := tomlQuotedSegment.ReplaceAllStringFunc(raw, func(seg string) string {
		if strings.HasPrefix(seg, "'") {
			return seg[1 : len(seg)-1]
		}
		if decoded, err := strconv.Unquote(seg); err == nil {
			return decoded
		}
		return seg[1 : len(seg)-1]
	})
	return strings.ToLower(strings.Map(func(c rune) rune {
		if c == ' ' || c == '\t' {
			return -1
		}
		return c
	}, unquoted))
}

// credentialTable matches a table name that marks its key-values as credential fields, as http_headers does.
var credentialTable = regexp.MustCompile(`(?i)` + redact.Name)

// tables hides the values below a TOML table header named like a credential, such as Codex's
// [model_providers.aiven.http_headers], as lists does for an inline table: a key-value there is a member of that
// field, so the project selector is kept only as a direct member named X-Aiven-Project, and only where the file's
// Reference accepts it. Below other headers the text is left to the later passes.
func (r redactor) tables(text string) string {
	var b strings.Builder
	for {
		loc := tableHeader.FindStringSubmatchIndex(text)
		if loc == nil {
			return b.String() + text
		}
		name := decodeTOMLTableName(text[loc[2]:loc[3]])
		b.WriteString(text[:loc[1]])
		text = text[loc[1]:]
		if credentialTable.MatchString(name) {
			text = text[r.container(&b, text, 1, name, true):]
		}
	}
}

// container copies to b the credential container field holds, which text starts with, hiding its values and comments,
// and returns how much of text it read. depth is how deeply the start is nested: 0 for an inline array or object,
// which ends where it closes, or 1 for the body of a TOML table, which with table set ends before the next header.
func (r redactor) container(
	b *strings.Builder,
	text string,
	depth int,
	field string,
	table bool,
) int {
	// key is the name of the value about to be read, so the project selector stays visible inside a header map.
	i, key := 0, ""
	for i < len(text) {
		c := text[i]
		if table && depth == 1 && (i == 0 || text[i-1] == '\n') && headerAt(text[i:]) {
			return i
		}
		switch {
		case c == '[' || c == '{':
			depth, key = depth+1, ""
		case c == ']' || c == '}':
			depth, key = depth-1, ""
		case c == '#' || strings.HasPrefix(text[i:], "//"):
			open := 1
			if c == '/' {
				open = 2
			}
			end := strings.IndexByte(text[i:], '\n')
			if end < 0 {
				end = len(text) - i
			}
			b.WriteString(text[i:i+open] + r.blank(text[i+open:i+end]))
			i += end
			continue
		case strings.HasPrefix(text[i:], "/*"):
			end := strings.Index(text[i+2:], "*/")
			if end < 0 {
				b.WriteString("/*" + r.blank(text[i+2:]))
				i = len(text)
				continue
			}
			b.WriteString("/*" + r.blank(text[i+2:i+2+end]) + "*/")
			i += end + 4
			continue
		case c == '"' || c == '\'':
			// Only a direct member of the container can be the selector, so deeper names are not kept.
			member := &key
			if depth != 1 {
				member = new(string)
			}
			i = r.listString(b, text, i, field, member)
			continue
		case bare(c):
			end := i + 1
			for end < len(text) && (bare(text[end]) || text[end] == ':') {
				end++
			}
			tok, rest := text[i:end], strings.TrimLeft(text[end:], " \t")
			// A number can be a key, such as a PIN; other bare words are field names, booleans and the like.
			number := digit(tok[0]) ||
				len(tok) > 1 && strings.IndexByte("+-.", tok[0]) >= 0 && digit(tok[1])
			isKey := rest != "" && (rest[0] == '=' || rest[0] == ':')
			// The file's Reference may accept a number a direct member holds, such as a refresh interval it writes.
			kept := depth == 1 && r.listKeeps(field, `"`+tok+`"`)
			if number && !isKey && !kept {
				b.WriteString(r.hide(tok))
			} else {
				b.WriteString(text[i:end])
			}
			key = ""
			if isKey {
				key = tok
			}
			i = end
			continue
		}
		b.WriteByte(c)
		i++
		if depth == 0 {
			break
		}
	}
	return i
}

// headerAt reports whether the line text starts with is a TOML table header.
func headerAt(text string) bool {
	if end := strings.IndexByte(text, '\n'); end >= 0 {
		text = text[:end]
	}
	return tableHeader.MatchString(text)
}

// listString copies the string at text[i] inside the credential container field to b, hidden unless it is a field
// name, keeps allows it or it is the project selector named *key, and returns where the string ends. A field name
// becomes *key.
func (r redactor) listString(
	b *strings.Builder,
	text string,
	i int,
	field string,
	key *string,
) int {
	c := text[i]
	delim := text[i : i+1]
	if strings.HasPrefix(text[i:], strings.Repeat(delim, 3)) {
		delim = strings.Repeat(delim, 3)
	}
	multi := len(delim) == 3
	end := i + len(delim)
	for end < len(text) && !strings.HasPrefix(text[end:], delim) && (multi || text[end] != '\n') {
		if c == '"' && text[end] == '\\' && end+1 < len(text) && (multi || text[end+1] != '\n') {
			end++
		}
		end++
	}
	body, closed := text[i+len(delim):end], strings.HasPrefix(text[end:], delim)
	if closed && !multi {
		rest := strings.TrimLeft(text[end+1:], " \t")
		name, value := strings.ToLower(*key), unquoted(delim, body)
		*key = ""
		if rest != "" && (rest[0] == ':' || rest[0] == '=') {
			*key = body
			b.WriteString(text[i : end+1])
			return end + 1
		}
		container, _ := fieldValue(field, `""`)
		if r.listKeeps(field, delim+body+delim) || r.selector(container, name, value) {
			b.WriteString(text[i : end+1])
			return end + 1
		}
	}
	*key = ""
	value := body
	if closed && !multi {
		value = unquoted(delim, body)
	}
	b.WriteString(delim + r.hideAs(body, value))
	if !closed {
		return end
	}
	b.WriteString(delim)
	return end + len(delim)
}

// blank hides a comment's text, keeping one leading space so it still reads as a comment.
func (r redactor) blank(text string) string {
	body := strings.TrimLeft(text, " \t")
	if strings.TrimSpace(body) == "" {
		return text
	}
	return text[:min(len(text)-len(body), 1)] + r.hide(body)
}

// bare reports whether c can start a TOML bare key or literal.
func bare(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || digit(c) ||
		strings.IndexByte("_+.-", c) >= 0
}

func digit(c byte) bool { return c >= '0' && c <= '9' }

// quoted reports whether the end of text lies inside a string or comment opened on its last line.
func quoted(text string) bool {
	var quote byte
	for i := strings.LastIndexByte(text, '\n') + 1; i < len(text); i++ {
		switch c := text[i]; {
		case quote == 0 && (c == '"' || c == '\''):
			quote = c
		case quote == 0 && (c == '#' || strings.HasPrefix(text[i:], "//")):
			return true
		case c == quote:
			quote = 0
		case quote == '"' && c == '\\':
			i++
		}
	}
	return quote != 0
}

// listKeeps is keeps for a string inside a credential field's list or object, where no token count is kept.
func (r redactor) listKeeps(field, quoted string) bool {
	name, v := fieldValue(field, quoted)
	return r.located(name, v)
}

// fieldValue is the lower-cased name of field, given with its separator, and the unescaped value of quoted.
func fieldValue(field, quoted string) (string, string) {
	name := strings.ToLower(strings.TrimRight(field, "\"' \t:="))
	v := quoted[1 : len(quoted)-1]
	if quoted[0] == '"' {
		if u, err := strconv.Unquote(quoted); err == nil {
			v = u
		}
	}
	return name, v
}

// replaceWhole is ReplaceAllStringFunc that also tells f whether the match starts a name: a match that begins inside
// a longer name, as max_tokens does in secret/max_tokens, says nothing about what the whole name holds.
func replaceWhole(re *regexp.Regexp, text string, f func(m string, whole bool) string) string {
	var b strings.Builder
	last := 0
	for _, loc := range re.FindAllStringIndex(text, -1) {
		whole := loc[0] == 0 || startsName(text[:loc[0]])
		b.WriteString(text[last:loc[0]])
		b.WriteString(f(text[loc[0]:loc[1]], whole))
		last = loc[1]
	}
	b.WriteString(text[last:])
	return b.String()
}

// startsName reports whether a name can start right after before: at the start of a line or after an opening quote.
// Anything else, such as a space, comma or brace, can also stand inside a quoted name, so it does not count.
func startsName(before string) bool {
	switch last := before[len(before)-1]; last {
	case '\n', '\r':
		return true
	case '"', '\'':
		return len(before) < 2 || before[len(before)-2] != '\\'
	}
	return false
}

// shownModel is a configured model value as setup prints it: a value shaped like a key, pasted there by mistake, is
// hidden. Control sequences and control/bidi characters go before redaction so a split token cannot be reassembled.
func shownModel(model string) string {
	return redact.SanitizeLine(model, "<redacted>")
}

// keeps reports whether a credential field's quoted value only says where a key is. field is the name with its
// separator; a JSON value is compared unescaped, since the launcher's helper command holds quotes.
func (r redactor) keeps(field, quoted string) bool {
	name, v := fieldValue(field, quoted)
	// A count equal to a value already hidden is hidden too, or it would give that value away.
	return redact.Count(name, v) && r.seen[v] == 0 || r.located(name, v) || r.selector("", name, v)
}

// located reports whether v, the value of the credential field name or a string inside it, only says where a key is.
// A token count is not among them: inside a list or object the name belongs to the container, not to the value.
func (r redactor) located(name, v string) bool {
	return v == "" || launcherValue(v) || r.reference != nil && r.reference(name, v)
}

// projectHeaderLine is the selector header as one line of a headers field, as in ANTHROPIC_CUSTOM_HEADERS.
var projectHeaderLine = regexp.MustCompile(
	`(?i)^` + regexp.QuoteMeta(gateway.ProjectHeader) + `:[ \t]*(\S+)[ \t]*$`,
)

// selector reports whether v is the X-Aiven-Project selector rather than a credential, which a headers field would
// otherwise hide. The project id is not secret and a setup preview must show which project a tool will select, but
// only a file whose Reference accepts harness.ProjectHeader with the id shows it, and only at the header itself. name
// is the value's own field name and container the name of the headers object or table holding it, "" when name is a
// whole field, both lower case. The selector is a direct member named X-Aiven-Project of a headers container, a
// dotted key ending in it under a headers table, or a headers field holding exactly that one header line, and its
// value is a project UUID. A sibling header holding the same text, a selector under any other credential name, and an
// id the diff hides elsewhere, which keeping it here would give away, stay hidden.
func (r redactor) selector(container, name, v string) bool {
	if r.reference == nil {
		return false
	}
	header := strings.ToLower(gateway.ProjectHeader)
	id := ""
	switch {
	case container != "":
		if strings.Contains(container, "header") && name == header {
			id = v
		}
	case strings.HasSuffix(name, "."+header):
		if strings.Contains(strings.TrimSuffix(name, "."+header), "header") {
			id = v
		}
	case strings.Contains(name, "header"):
		if m := projectHeaderLine.FindStringSubmatch(v); m != nil {
			id = m[1]
		}
	}
	return gateway.ValidProject(id) && r.reference(header, id) && r.seen[id] == 0 && r.seen[v] == 0
}
