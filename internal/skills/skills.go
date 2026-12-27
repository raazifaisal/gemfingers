// Package skills builds the compact workspace index included in MCP instructions.
//
// It uses only <workspace>/AGENTS.md, <workspace>/CLAUDE.md, and
// <workspace>/.agents/skills/*/SKILL.md, and only after the owner has accepted
// them (see package trust). Frontmatter name and description are sanitized.
// File bodies are never copied into the index.
package skills

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode"

	"gemfingers/internal/secretfile"
	"gemfingers/internal/trust"
)

const (
	// MaxSkills is the most skills kept in the index.
	MaxSkills = 200
	// InstructionBudget is the UTF-8 byte cap for the whole initialize text.
	InstructionBudget = 8192
	// MaxConventionContentBytes is the UTF-8 byte cap per inlined convention file.
	MaxConventionContentBytes = 16 * 1024
	maxContextJSONBytes       = 56 * 1024
	nameLimit                 = 64
	descriptionLimit          = 160
	frontmatterBytes          = 8192
	noDescription             = "(no description)"
	binaryConventionNote      = "Binary file. It was not inlined."
)

var ansi = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]`)

// Convention is one project convention file at the workspace root.
type Convention struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

// ConventionContext is one live project convention file with inlined contents.
type ConventionContext struct {
	Name      string `json:"name"`
	Path      string `json:"path"`
	Content   string `json:"content"`
	Truncated bool   `json:"truncated"`
}

// Skill is one indexed SKILL.md, without its body.
type Skill struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Path        string `json:"path"`
}

// Index is the capability list for one workspace.
type Index struct {
	Workspace   string       `json:"workspace"`
	Conventions []Convention `json:"conventions"`
	Skills      []Skill      `json:"skills"`
	Omitted     int          `json:"omitted"`
	// NotAccepted is set instead of the lists while the files wait for the owner.
	NotAccepted string `json:"notAccepted,omitempty"`
}

// WorkspaceContext is the live capability and inlined convention payload for workspace_context.
type WorkspaceContext struct {
	Workspace   string              `json:"workspace"`
	Now         any                 `json:"now,omitempty"` // What the server adds. It counts for the limit too.
	Conventions []ConventionContext `json:"conventions"`
	Skills      []Skill             `json:"skills"`
	Omitted     int                 `json:"omitted"`
	NotAccepted string              `json:"notAccepted,omitempty"`
}

// JSON encodes the live workspace context within maxContextJSONBytes.
func (ctx WorkspaceContext) JSON() (string, error) {
	return ctx.jsonWithin(maxContextJSONBytes)
}

func (ctx WorkspaceContext) jsonWithin(limit int) (string, error) {
	conventions := ctx.Conventions
	if conventions == nil {
		conventions = []ConventionContext{}
	}
	skills := ctx.Skills
	if skills == nil {
		skills = []Skill{}
	}
	out, fits, err := fitSkills(skills, ctx.Omitted, func(sub []Skill, omitted int) (string, error) {
		return encodeJSON(WorkspaceContext{
			Now:         ctx.Now,
			Workspace:   ctx.Workspace,
			Conventions: conventions,
			Skills:      sub,
			Omitted:     omitted,
			NotAccepted: ctx.NotAccepted,
		})
	}, limit)
	if err != nil || fits || len(conventions) == 0 {
		return out, err
	}

	droppedOmitted := ctx.Omitted + len(skills)
	hi := 0
	for _, item := range conventions {
		if len(item.Content) > hi {
			hi = len(item.Content)
		}
	}
	lo := 0
	best := ""
	for lo <= hi {
		mid := lo + (hi-lo)/2
		cand, cErr := encodeJSON(WorkspaceContext{
			Now:         ctx.Now,
			Workspace:   ctx.Workspace,
			Conventions: capConventions(conventions, mid),
			Skills:      []Skill{},
			Omitted:     droppedOmitted,
		})
		if cErr != nil {
			return "", cErr
		}
		if len(cand) <= limit {
			best = cand
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}
	if best != "" {
		return best, nil
	}
	return encodeJSON(WorkspaceContext{
		Now:         ctx.Now,
		Workspace:   ctx.Workspace,
		Conventions: capConventions(conventions, 0),
		Skills:      []Skill{},
		Omitted:     droppedOmitted,
	})
}

func fitSkills(skills []Skill, omitted int, encodeFn func([]Skill, int) (string, error), limit int) (string, bool, error) {
	out, err := encodeFn(skills, omitted)
	if err != nil {
		return "", false, err
	}
	if len(out) <= limit {
		return out, true, nil
	}
	if len(skills) == 0 {
		return out, false, nil
	}
	lo, hi := 0, len(skills)
	best := ""
	for lo <= hi {
		mid := lo + (hi-lo)/2
		cand, cErr := encodeFn(skills[:mid], omitted+(len(skills)-mid))
		if cErr != nil {
			return "", false, cErr
		}
		if len(cand) <= limit {
			best = cand
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}
	if best != "" {
		return best, true, nil
	}
	fallback, fErr := encodeFn([]Skill{}, omitted+len(skills))
	if fErr != nil {
		return "", false, fErr
	}
	return fallback, len(fallback) <= limit, nil
}

func capConventions(conventions []ConventionContext, capBytes int) []ConventionContext {
	out := make([]ConventionContext, len(conventions))
	for i, item := range conventions {
		if len(item.Content) <= capBytes {
			out[i] = item
			continue
		}
		out[i] = ConventionContext{
			Name:      item.Name,
			Path:      item.Path,
			Content:   string(trimUTF8([]byte(item.Content), capBytes)),
			Truncated: true,
		}
	}
	return out
}

func encodeJSON(v any) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	return strings.TrimRight(buf.String(), "\n"), nil
}

// read returns the instruction files without the values of secret files. This is
// after the check that the owner has accepted them, and before any cut.
func read(root string) trust.Set {
	set := trust.Read(root)
	for i, file := range set.Files {
		set.Files[i].Data = []byte(secretfile.For(root).Hide(string(file.Data)))
	}
	return set
}

// Load builds the index from the instruction files that the owner accepted.
func Load(root string) Index { return build(read(root)) }

// LoadContext returns the live workspace context with inlined AGENTS.md/CLAUDE.md bodies and the up-to-date skills index.
func LoadContext(root string) WorkspaceContext {
	set := read(root)
	idx := build(set)
	ctx := WorkspaceContext{
		Workspace:   idx.Workspace,
		Conventions: make([]ConventionContext, 0, len(idx.Conventions)),
		Skills:      idx.Skills,
		Omitted:     idx.Omitted,
		NotAccepted: idx.NotAccepted,
	}
	for _, item := range idx.Conventions {
		for _, file := range set.Files {
			if file.Path == item.Name {
				content, truncated := conventionBody(file.Data)
				ctx.Conventions = append(ctx.Conventions, ConventionContext{
					Name: item.Name, Path: item.Path, Content: content, Truncated: truncated,
				})
			}
		}
	}
	return ctx
}

// Render appends the index to static. The workspace root and convention files
// stay ahead of skills. budget is a UTF-8 byte cap for the whole string.
func Render(static, workspace string, index Index) string {
	return render(static, workspace, index, InstructionBudget)
}

func render(static, workspace string, index Index, budget int) string {
	var chunks []string
	chunks = append(chunks, static, "Workspace root: "+workspace+"\n")
	if len(index.Conventions) > 0 {
		chunks = append(chunks, "\n")
		for _, item := range index.Conventions {
			chunks = append(chunks, item.Name+": "+item.Path+" — project convention; read this file before acting.\n")
		}
	}
	if index.NotAccepted != "" {
		chunks = append(chunks, "\n"+index.NotAccepted+"\n")
	}
	base := strings.Join(chunks, "")
	if len(index.Skills) == 0 && index.Omitted == 0 {
		return base
	}
	header := "\nSkills:\n"
	lines := make([]string, len(index.Skills))
	for i, item := range index.Skills {
		lines[i] = item.Name + " — " + item.Description + " — " + item.Path + "\n"
	}
	prefix := base + header
	fits := func(text string) bool { return len(text) <= budget }
	var shown []string
	for i, line := range lines {
		rest := len(lines) - i - 1 + index.Omitted
		tail := ""
		if rest > 0 {
			tail = overflow(rest)
		}
		if fits(prefix + strings.Join(shown, "") + line + tail) {
			shown = append(shown, line)
			continue
		}
		note := overflow(len(lines) - i + index.Omitted)
		if fits(prefix + strings.Join(shown, "") + note) {
			return prefix + strings.Join(shown, "") + note
		}
		if fits(base + strings.Join(shown, "") + note) {
			return base + strings.Join(shown, "") + note
		}
		if fits(base + note) {
			return base + note
		}
		return base
	}
	if index.Omitted > 0 {
		note := overflow(index.Omitted)
		if fits(prefix + strings.Join(shown, "") + note) {
			return prefix + strings.Join(shown, "") + note
		}
		if fits(base + strings.Join(shown, "") + note) {
			return base + strings.Join(shown, "") + note
		}
		if fits(base + note) {
			return base + note
		}
		return base
	}
	return prefix + strings.Join(shown, "")
}

func overflow(count int) string {
	return fmt.Sprintf("… and %d more skills, call workspace_context\n", count)
}

// build makes the index from one Set, so that the text that is sent is the text
// that was accepted.
func build(set trust.Set) Index {
	idx := Index{Workspace: set.Workspace, Conventions: []Convention{}, Skills: []Skill{}}
	if !set.Accepted() {
		idx.NotAccepted = set.Notice()
		return idx
	}
	for _, file := range set.Files {
		full := filepath.Join(set.Workspace, filepath.FromSlash(file.Path))
		folder, isSkill := strings.CutPrefix(path.Dir(file.Path), trust.SkillsDir+"/")
		if !isSkill {
			idx.Conventions = append(idx.Conventions, Convention{Name: file.Path, Path: full})
			continue
		}
		head := file.Data[:min(len(file.Data), frontmatterBytes)]
		meta := parseFrontmatter(string(head))
		name := sanitizeField(meta["name"], nameLimit)
		if name == "" {
			name = sanitizeField(folder, nameLimit)
		}
		if name == "" {
			continue
		}
		description := sanitizeField(meta["description"], descriptionLimit)
		if description == "" {
			description = noDescription
		}
		idx.Skills = append(idx.Skills, Skill{Name: name, Description: description, Path: full})
	}
	sort.SliceStable(idx.Skills, func(i, j int) bool { return idx.Skills[i].Name < idx.Skills[j].Name })
	if extra := len(idx.Skills) - MaxSkills; extra > 0 {
		idx.Omitted = extra
		idx.Skills = idx.Skills[:MaxSkills]
	}
	return idx
}

func conventionBody(raw []byte) (text string, truncated bool) {
	if bytes.IndexByte(raw[:min(len(raw), 8192)], 0) >= 0 {
		return binaryConventionNote, true
	}
	truncated = len(raw) > MaxConventionContentBytes
	if truncated {
		raw = trimUTF8(raw, MaxConventionContentBytes)
	}
	return strings.ToValidUTF8(string(raw), "\uFFFD"), truncated
}

func trimUTF8(data []byte, limit int) []byte {
	if limit <= 0 {
		return nil
	}
	if limit > len(data) {
		limit = len(data)
	}
	raw := data[:limit]
	i := len(raw)
	for i > 0 && raw[i-1]&0xC0 == 0x80 {
		i--
	}
	if i > 0 {
		lead := raw[i-1]
		if lead >= 0xC0 {
			expected := 2
			if lead >= 0xE0 {
				expected = 3
			}
			if lead >= 0xF0 {
				expected = 4
			}
			if len(raw)-(i-1) < expected {
				return raw[:i-1]
			}
		}
	}
	return raw
}

func sanitizeField(text string, limit int) string {
	text = ansi.ReplaceAllString(text, "")
	var b strings.Builder
	for _, r := range text {
		switch r {
		case '\n', '\r', '\t':
			b.WriteByte(' ')
		case '—', '–':
			b.WriteByte('-')
		default:
			if unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Cs, unicode.Co, unicode.Cn) {
				continue
			}
			b.WriteRune(r)
		}
	}
	collapsed := strings.Join(strings.Fields(b.String()), " ")
	runes := []rune(collapsed)
	if len(runes) <= limit {
		return collapsed
	}
	return strings.TrimRightFunc(string(runes[:limit-1]), unicode.IsSpace) + "…"
}

func parseFrontmatter(text string) map[string]string {
	text = strings.TrimPrefix(text, "\uFEFF")
	lines := splitLines(text)
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		return nil
	}
	data := map[string]string{}
	index := 1
	for index < len(lines) {
		line := lines[index]
		if strings.TrimSpace(line) == "---" {
			return data
		}
		if strings.TrimSpace(line) == "" || strings.HasPrefix(strings.TrimLeft(line, " \t"), "#") || (len(line) > 0 && (line[0] == ' ' || line[0] == '\t')) || !strings.Contains(line, ":") {
			index++
			continue
		}
		key, raw, _ := strings.Cut(line, ":")
		key = strings.TrimSpace(key)
		value, next := takeValue(lines, index, strings.TrimSpace(raw))
		index = next
		if key != "" {
			if _, exists := data[key]; !exists {
				data[key] = value
			}
		}
	}
	return nil
}

func takeValue(lines []string, index int, raw string) (string, int) {
	switch raw {
	case ">", ">-", ">+", "|", "|-", "|+":
		return block(lines, index+1)
	}
	if raw == "" && index+1 < len(lines) {
		next := lines[index+1]
		if next != "" && (next[0] == ' ' || next[0] == '\t') {
			return block(lines, index+1)
		}
	}
	return unquote(raw), index + 1
}

func block(lines []string, index int) (string, int) {
	parts := []string{}
	for index < len(lines) {
		line := lines[index]
		if strings.TrimSpace(line) == "---" {
			break
		}
		if strings.TrimSpace(line) != "" && (line[0] != ' ' && line[0] != '\t') {
			break
		}
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			parts = append(parts, trimmed)
		}
		index++
	}
	return strings.Join(parts, " "), index
}

func unquote(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if raw[0] == '"' || raw[0] == '\'' {
		quote := raw[0]
		var out strings.Builder
		escaped := false
		for i := 1; i < len(raw); i++ {
			char := raw[i]
			if escaped {
				if quote == '"' && (char == 'n' || char == 't') {
					out.WriteByte(' ')
				} else if char == quote || char == '\\' {
					out.WriteByte(char)
				} else {
					out.WriteByte(char)
				}
				escaped = false
				continue
			}
			if char == '\\' && quote == '"' {
				escaped = true
				continue
			}
			if char == quote {
				return out.String()
			}
			out.WriteByte(char)
		}
		return out.String()
	}
	if before, _, ok := strings.Cut(raw, " #"); ok {
		return strings.TrimRight(before, " \t")
	}
	return raw
}

func splitLines(text string) []string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	lines := strings.Split(text, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}
