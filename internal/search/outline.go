package search

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"gemfingers/internal/files"
	"gemfingers/internal/secretfile"
	"gemfingers/internal/toolerr"
)

const (
	defaultOutlineDepth = 4
	maxOutlineDepth     = 10
	defaultOutlineFiles = 80
	maxOutlineFiles     = 300
	maxOutlineFileBytes = 2 * 1024 * 1024
	maxOutlineOutBytes  = 48 * 1024
)

var outlineSkipDirs = map[string]struct{}{
	".git": {}, "node_modules": {}, ".venv": {}, "__pycache__": {},
	"dist": {}, "vendor": {}, "build": {}, "target": {}, ".next": {},
}

// OutlineOptions controls CodeOutline traversal and filtering.
type OutlineOptions struct {
	MaxDepth       int
	MaxFiles       int
	IncludePrivate *bool
}

type outlineSymbol struct {
	line    int
	endLine int
	indent  int
	text    string
}

// CodeOutline extracts a compact structural outline (symbols, signatures, headings, and line numbers)
// for a single file or directory tree without invoking any LLM.
// path is inside root.
func CodeOutline(root, path string, opt OutlineOptions, allow Allow) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", toolerr.New("path does not exist")
		}
		return "", err
	}
	clean, err := allow(path)
	if err != nil {
		return "", err
	}

	if !info.IsDir() {
		includePriv := true
		if opt.IncludePrivate != nil {
			includePriv = *opt.IncludePrivate
		}
		header, syms, err := outlineSingleFile(root, clean, path, includePriv)
		if err != nil {
			return "", err
		}
		var b strings.Builder
		b.WriteString(header)
		if len(syms) == 0 {
			b.WriteString("\n  (no top-level symbols found)")
			return b.String(), nil
		}
		for _, s := range syms {
			b.WriteByte('\n')
			b.WriteString(formatSymbol(s))
		}
		return b.String(), nil
	}

	maxDepth := opt.MaxDepth
	if maxDepth <= 0 {
		maxDepth = defaultOutlineDepth
	}
	if maxDepth > maxOutlineDepth {
		maxDepth = maxOutlineDepth
	}
	maxFiles := opt.MaxFiles
	if maxFiles <= 0 {
		maxFiles = defaultOutlineFiles
	}
	if maxFiles > maxOutlineFiles {
		maxFiles = maxOutlineFiles
	}
	includePriv := false
	if opt.IncludePrivate != nil {
		includePriv = *opt.IncludePrivate
	}

	type match struct{ path, clean string }
	var matches []match
	walkErr := filepath.WalkDir(path, func(current string, entry fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if current == path {
			return nil
		}
		rel, rErr := filepath.Rel(path, current)
		if rErr != nil {
			return nil
		}
		depth := strings.Count(rel, string(os.PathSeparator)) + 1
		if entry.IsDir() {
			if _, skip := outlineSkipDirs[entry.Name()]; skip {
				return filepath.SkipDir
			}
			if depth >= maxDepth {
				return filepath.SkipDir
			}
			if !allow.ok(current) {
				return filepath.SkipDir
			}
			return nil
		}
		if depth > maxDepth {
			return nil
		}
		if !supportsOutline(current) {
			return nil
		}
		clean, err := allow(current)
		if err != nil {
			return nil
		}
		matches = append(matches, match{current, clean})
		return nil
	})
	if walkErr != nil {
		return "", walkErr
	}
	slices.SortFunc(matches, func(a, b match) int { return strings.Compare(a.path, b.path) })
	totalMatched := len(matches)
	if totalMatched == 0 {
		return fmt.Sprintf("Outline of %s (0 supported files found)", path), nil
	}

	truncatedFiles := false
	if len(matches) > maxFiles {
		matches = matches[:maxFiles]
		truncatedFiles = true
	}

	var b strings.Builder
	fmt.Fprintf(&b, "Outline of %s (%d files matched, showing up to %d, include_private=%t):", path, totalMatched, len(matches), includePriv)
	omittedBySize := 0
	for i, m := range matches {
		rel, err := filepath.Rel(path, m.path)
		if err != nil {
			rel = filepath.Base(m.path)
		}
		rel = filepath.ToSlash(rel)
		header, syms, err := outlineSingleFile(root, m.clean, rel, includePriv)
		if err != nil {
			continue
		}
		var block strings.Builder
		block.WriteString("\n\n")
		block.WriteString(header)
		if len(syms) == 0 {
			if includePriv {
				block.WriteString("\n  (no top-level symbols found)")
			} else {
				block.WriteString("\n  (no exported symbols)")
			}
		} else {
			for _, s := range syms {
				block.WriteByte('\n')
				block.WriteString(formatSymbol(s))
			}
		}
		if b.Len()+block.Len() > maxOutlineOutBytes {
			omittedBySize = totalMatched - i
			break
		}
		b.WriteString(block.String())
	}
	if omittedBySize > 0 {
		fmt.Fprintf(&b, "\n\n... %d more files omitted due to output size limit; narrow Path or MaxDepth.", omittedBySize)
	} else if truncatedFiles {
		fmt.Fprintf(&b, "\n\n... %d more files omitted (MaxFiles=%d); narrow Path or raise MaxFiles.", totalMatched-len(matches), maxFiles)
	}
	return b.String(), nil
}

func formatSymbol(s outlineSymbol) string {
	loc := fmt.Sprintf("L%d", s.line)
	if s.endLine > s.line {
		loc = fmt.Sprintf("L%d-%d", s.line, s.endLine)
	}
	pad := strings.Repeat("  ", s.indent)
	return fmt.Sprintf("  %-10s %s%s", loc, pad, clipRunes(s.text, 140))
}

func supportsOutline(path string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	switch ext {
	case ".go", ".py", ".ts", ".tsx", ".js", ".jsx", ".mts", ".mjs", ".cjs",
		".rs", ".java", ".kt", ".cs", ".swift", ".c", ".h", ".cc", ".cpp", ".hpp",
		".rb", ".php", ".sh", ".bash", ".md", ".mdx":
		return true
	default:
		return false
	}
}

func outlineSingleFile(root, path, label string, includePrivate bool) (header string, syms []outlineSymbol, err error) {
	defer func() { // Before formatSymbol cuts the text.
		for i := range syms {
			syms[i].text = secretfile.For(root).Hide(syms[i].text)
		}
	}()
	file, info, err := files.Open(root, path)
	if err != nil {
		return "", nil, err
	}
	defer file.Close()
	if info.Size() > maxOutlineFileBytes {
		return "", nil, toolerr.Newf("file %s exceeds %d MB outline limit", label, maxOutlineFileBytes/(1024*1024))
	}
	raw, err := io.ReadAll(file)
	if err != nil {
		return "", nil, err
	}
	if bytes.IndexByte(raw[:minInt(len(raw), 2048)], 0) >= 0 {
		return "", nil, toolerr.New("binary file cannot be outlined")
	}
	raw = bytes.TrimPrefix(raw, []byte{0xef, 0xbb, 0xbf})
	ext := strings.ToLower(filepath.Ext(path))
	lines := splitKeep(decodeReplace(raw))
	lineCount := len(lines)

	switch ext {
	case ".go":
		pkg, syms, err := outlineGo(path, raw, includePrivate)
		if err == nil {
			header := fmt.Sprintf("%s (%d lines, package %s)", label, lineCount, pkg)
			return header, syms, nil
		}
		// Fall back to line scanner if Go file has syntax errors.
		return fmt.Sprintf("%s (%d lines, go fallback)", label, lineCount), outlineGenericGo(lines, includePrivate), nil
	case ".py":
		return fmt.Sprintf("%s (%d lines)", label, lineCount), outlinePython(lines, includePrivate), nil
	case ".ts", ".tsx", ".js", ".jsx", ".mts", ".mjs", ".cjs":
		return fmt.Sprintf("%s (%d lines)", label, lineCount), outlineJS(lines, includePrivate), nil
	case ".rs":
		return fmt.Sprintf("%s (%d lines)", label, lineCount), outlineRust(lines, includePrivate), nil
	case ".md", ".mdx":
		return fmt.Sprintf("%s (%d lines)", label, lineCount), outlineMarkdown(lines), nil
	default:
		return fmt.Sprintf("%s (%d lines)", label, lineCount), outlineCLike(lines, ext, includePrivate), nil
	}
}

func outlineGo(path string, raw []byte, includePrivate bool) (string, []outlineSymbol, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, raw, 0)
	if err != nil {
		return "", nil, err
	}
	var syms []outlineSymbol
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			name := d.Name.Name
			if !includePrivate && !ast.IsExported(name) && name != "main" && name != "init" {
				continue
			}
			sig := formatGoFunc(fset, d)
			syms = append(syms, outlineSymbol{
				line:    fset.Position(d.Pos()).Line,
				endLine: fset.Position(d.End()).Line,
				text:    sig,
			})
		case *ast.GenDecl:
			if d.Tok != token.TYPE {
				continue
			}
			for _, spec := range d.Specs {
				ts, ok := spec.(*ast.TypeSpec)
				if !ok {
					continue
				}
				if !includePrivate && !ast.IsExported(ts.Name.Name) {
					continue
				}
				kind := goTypeKind(ts.Type)
				syms = append(syms, outlineSymbol{
					line:    fset.Position(ts.Pos()).Line,
					endLine: fset.Position(ts.End()).Line,
					text:    fmt.Sprintf("type %s %s", ts.Name.Name, kind),
				})
			}
		}
	}
	return file.Name.Name, syms, nil
}

func formatGoFunc(fset *token.FileSet, fn *ast.FuncDecl) string {
	stub := &ast.FuncDecl{
		Recv: fn.Recv,
		Name: fn.Name,
		Type: fn.Type,
	}
	var buf bytes.Buffer
	if err := printer.Fprint(&buf, fset, stub); err != nil {
		return "func " + fn.Name.Name + "(...)"
	}
	return strings.Join(strings.Fields(buf.String()), " ")
}

func goTypeKind(expr ast.Expr) string {
	switch expr.(type) {
	case *ast.StructType:
		return "struct"
	case *ast.InterfaceType:
		return "interface"
	case *ast.FuncType:
		return "func"
	case *ast.MapType:
		return "map"
	case *ast.ArrayType:
		return "slice/array"
	default:
		return "alias"
	}
}

var (
	reGoFallback = regexp.MustCompile(`^(func\s+(?:\([^)]*\)\s*)?([A-Za-z_]\w*)\s*\([^)]*\).*|type\s+([A-Za-z_]\w*)\s+\S+)`)
	rePySymbol   = regexp.MustCompile(`^([ \t]*)(async\s+def|def|class)\s+([A-Za-z_]\w*)(\s*[\(:][^#]*)?`)
	reJSSymbol   = regexp.MustCompile(`^(?:(export)\s+(?:default\s+)?)?(?:(declare)\s+)?(?:(?:async\s+)?function(?:\s*\*\s*|\s+)|(?:class|interface|type|enum)\s+)([A-Za-z_$][\w$]*)`)
	reJSConstFn  = regexp.MustCompile(`^(?:(export)\s+)?(?:const|let|var)\s+([A-Za-z_$][\w$]*)\s*=\s*(?:async\s*)?(?:function\b|\([^)]*\)\s*(?::[^=]+)?=>)`)
	reRustSymbol = regexp.MustCompile(`^(?:(pub(?:\([^)]*\))?)\s+)?(?:(async)\s+)?(fn|struct|enum|trait|mod|type)\s+([A-Za-z_]\w*)`)
	reRustImpl   = regexp.MustCompile(`^impl(?:<[^>]*>)?\s+([A-Za-z_][^{\n]+)`)
	reShellFunc  = regexp.MustCompile(`^(?:function\s+([A-Za-z_][\w-]*)\s*(?:\(\s*\))?|([A-Za-z_]\w*)\s*\(\s*\))\s*\{`)
	reRubySym    = regexp.MustCompile(`^([ \t]*)(class|module|def)\s+([A-Za-z_][\w:!?=]*)`)
	reCLikeClass = regexp.MustCompile(`^(?:(public|protected|private|internal|export|abstract|final|static|sealed|open|data)\s+)*(class|interface|struct|enum|record|protocol)\s+([A-Za-z_]\w*)`)
	reCLikeFunc  = regexp.MustCompile(`^(?:(public|protected|private|internal|static|async|virtual|override|final|inline|extern|suspend)\s+)+[A-Za-z_][\w<>\[\]*&\s:]*?\s+([A-Za-z_]\w*)\s*\([^;]*\)\s*(?:\{|$)`)
	reMDHeading  = regexp.MustCompile(`^(#{1,4})\s+(.+?)\s*#*$`)
)

func outlineGenericGo(lines []string, includePrivate bool) []outlineSymbol {
	var out []outlineSymbol
	for i, line := range lines {
		m := reGoFallback.FindStringSubmatch(strings.TrimRight(line, " \t"))
		if m == nil {
			continue
		}
		name := m[2]
		if name == "" {
			name = m[3]
		}
		if !includePrivate && !isUpperStart(name) && name != "main" && name != "init" {
			continue
		}
		out = append(out, outlineSymbol{line: i + 1, text: strings.TrimSpace(strings.TrimSuffix(m[1], "{"))})
	}
	return out
}

func outlinePython(lines []string, includePrivate bool) []outlineSymbol {
	var out []outlineSymbol
	open := ""
	for i, line := range lines {
		inText := open != ""
		open = openQuotes(line, open)
		m := rePySymbol.FindStringSubmatch(line)
		if m == nil || inText {
			continue
		}
		indentSpaces := len(strings.ReplaceAll(m[1], "\t", "    "))
		kind := m[2]
		name := m[3]
		if !includePrivate && strings.HasPrefix(name, "_") && name != "__init__" {
			continue
		}
		indent := indentSpaces / 4
		if indent > 3 {
			indent = 3
		}
		sig := strings.TrimSpace(kind + " " + name + strings.TrimSpace(m[4]))
		sig = strings.TrimSuffix(sig, ":")
		out = append(out, outlineSymbol{line: i + 1, indent: indent, text: sig})
	}
	return out
}

// openQuotes returns the triple quotes that are open after line, or "". open is
// what was open before it.
func openQuotes(line, open string) string {
	for i := 0; i < len(line); {
		rest := line[i:]
		switch {
		case rest[0] == '\\':
			i += 2
		case open != "" && strings.HasPrefix(rest, open):
			i += len(open)
			open = ""
		case open != "":
			i++
		case strings.HasPrefix(rest, `"""`) || strings.HasPrefix(rest, "'''"):
			open = rest[:3]
			i += 3
		case rest[0] == '"' || rest[0] == '\'':
			open = rest[:1]
			i++
		case rest[0] == '#':
			return ""
		default:
			i++
		}
	}
	if len(open) == 1 { // A plain string ends with its line.
		return ""
	}
	return open
}

func outlineJS(lines []string, includePrivate bool) []outlineSymbol {
	var out []outlineSymbol
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "*") {
			continue
		}
		// Only match top-level declarations to avoid noisy nested helpers.
		if strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") {
			continue
		}
		if m := reJSSymbol.FindStringSubmatch(trimmed); m != nil {
			exported := m[1] != ""
			if !includePrivate && !exported {
				continue
			}
			sig := strings.TrimSpace(strings.TrimSuffix(trimmed, "{"))
			out = append(out, outlineSymbol{line: i + 1, text: sig})
			continue
		}
		if m := reJSConstFn.FindStringSubmatch(trimmed); m != nil {
			exported := m[1] != ""
			if !includePrivate && !exported {
				continue
			}
			sig := strings.TrimSpace(strings.TrimSuffix(trimmed, "{"))
			out = append(out, outlineSymbol{line: i + 1, text: sig})
		}
	}
	return out
}

func outlineRust(lines []string, includePrivate bool) []outlineSymbol {
	var out []outlineSymbol
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		m := reRustSymbol.FindStringSubmatch(trimmed)
		indent := 0
		if strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") {
			if m == nil || m[3] != "fn" { // Methods stand inside impl and trait.
				continue
			}
			indent = 1
		}
		if m != nil {
			isPub := m[1] != ""
			if !includePrivate && !isPub && m[4] != "main" {
				continue
			}
			sig := strings.TrimSpace(strings.TrimSuffix(trimmed, "{"))
			out = append(out, outlineSymbol{line: i + 1, indent: indent, text: sig})
			continue
		}
		if m := reRustImpl.FindStringSubmatch(trimmed); m != nil {
			out = append(out, outlineSymbol{line: i + 1, text: "impl " + strings.TrimSpace(m[1])})
		}
	}
	return out
}

func outlineMarkdown(lines []string) []outlineSymbol {
	var out []outlineSymbol
	var fenceChar byte
	fenceLen := 0
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		ch, n := leadingFence(trimmed)
		if fenceLen == 0 {
			if n >= 3 && (ch == '~' || !strings.ContainsRune(trimmed[n:], '`')) {
				fenceChar = ch
				fenceLen = n
				continue
			}
		} else {
			if ch == fenceChar && n >= fenceLen && strings.TrimSpace(trimmed[n:]) == "" {
				fenceChar = 0
				fenceLen = 0
			}
			continue
		}
		if m := reMDHeading.FindStringSubmatch(trimmed); m != nil {
			level := len(m[1]) - 1
			out = append(out, outlineSymbol{line: i + 1, indent: level, text: m[1] + " " + m[2]})
		}
	}
	return out
}

func leadingFence(trimmed string) (byte, int) {
	if len(trimmed) < 3 {
		return 0, 0
	}
	ch := trimmed[0]
	if ch != '`' && ch != '~' {
		return 0, 0
	}
	n := 0
	for n < len(trimmed) && trimmed[n] == ch {
		n++
	}
	if n < 3 {
		return 0, 0
	}
	return ch, n
}

func outlineCLike(lines []string, ext string, includePrivate bool) []outlineSymbol {
	var out []outlineSymbol
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "*") {
			continue
		}
		switch ext {
		case ".sh", ".bash":
			if m := reShellFunc.FindStringSubmatch(trimmed); m != nil {
				name := m[1] + m[2]
				if !includePrivate && strings.HasPrefix(name, "_") {
					continue
				}
				out = append(out, outlineSymbol{line: i + 1, text: "function " + name + "()"})
			}
		case ".rb":
			if m := reRubySym.FindStringSubmatch(line); m != nil {
				if !includePrivate && strings.HasPrefix(m[3], "_") {
					continue
				}
				indent := len(strings.ReplaceAll(m[1], "\t", "  ")) / 2
				if indent > 3 {
					indent = 3
				}
				out = append(out, outlineSymbol{line: i + 1, indent: indent, text: m[2] + " " + m[3]})
			}
		default:
			if m := reCLikeClass.FindStringSubmatch(trimmed); m != nil {
				if !includePrivate && m[1] == "private" {
					continue
				}
				out = append(out, outlineSymbol{line: i + 1, text: m[2] + " " + m[3]})
				continue
			}
			if m := reCLikeFunc.FindStringSubmatch(trimmed); m != nil {
				if !includePrivate && m[1] == "private" {
					continue
				}
				sig := strings.TrimSpace(strings.TrimSuffix(trimmed, "{"))
				out = append(out, outlineSymbol{line: i + 1, text: sig})
			}
		}
	}
	return out
}

func isUpperStart(s string) bool {
	for _, r := range s {
		return unicode.IsUpper(r)
	}
	return false
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
