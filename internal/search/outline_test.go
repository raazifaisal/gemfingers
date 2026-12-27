package search

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gemfingers/internal/pathid"
)

func TestCodeOutlineGoSingleAndDir(t *testing.T) {
	dir := pathid.Canonical(t.TempDir())
	goSrc := `package demo

type Server struct {
	Port int
}

type helper struct{}

func NewServer(port int) *Server {
	return &Server{Port: port}
}

func (s *Server) Start() error {
	return nil
}

func internalInit() {}
`
	goPath := filepath.Join(dir, "server.go")
	if err := os.WriteFile(goPath, []byte(goSrc), 0o644); err != nil {
		t.Fatal(err)
	}
	pySrc := `class Worker:
    def __init__(self, name):
        self.name = name

    def run(self):
        return True

    def _secret(self):
        pass

async def fetch(url):
    return url
`
	if err := os.WriteFile(filepath.Join(dir, "worker.py"), []byte(pySrc), 0o644); err != nil {
		t.Fatal(err)
	}
	mdSrc := "# Title\n```md\n# Not a heading\n```\n## Section\n"
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte(mdSrc), 0o644); err != nil {
		t.Fatal(err)
	}

	// Single file defaults to include_private=true.
	single, err := CodeOutline(dir, goPath, OutlineOptions{}, anyPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"package demo", "type Server struct", "type helper struct", "func NewServer(port int) *Server", "func (s *Server) Start() error", "func internalInit()"} {
		if !strings.Contains(single, want) {
			t.Fatalf("single outline missing %q:\n%s", want, single)
		}
	}

	// Directory mode defaults to include_private=false.
	dirOut, err := CodeOutline(dir, dir, OutlineOptions{}, anyPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"server.go", "type Server struct", "func NewServer(port int) *Server", "worker.py", "class Worker", "def __init__(self, name)", "def run(self)", "async def fetch(url)", "README.md", "# Title", "## Section"} {
		if !strings.Contains(dirOut, want) {
			t.Fatalf("dir outline missing %q:\n%s", want, dirOut)
		}
	}
	for _, unwanted := range []string{"type helper struct", "func internalInit()", "def _secret", "Not a heading"} {
		if strings.Contains(dirOut, unwanted) {
			t.Fatalf("dir outline should omit %q:\n%s", unwanted, dirOut)
		}
	}
}

func TestCodeOutlineBOMNestedFenceAndTruncation(t *testing.T) {
	dir := pathid.Canonical(t.TempDir())
	bomPy := append([]byte{0xef, 0xbb, 0xbf}, []byte("def bom_top():\n    return 1\n")...)
	bomPyPath := filepath.Join(dir, "bom.py")
	if err := os.WriteFile(bomPyPath, bomPy, 0o644); err != nil {
		t.Fatal(err)
	}
	pyOut, err := CodeOutline(dir, bomPyPath, OutlineOptions{}, anyPath)
	if err != nil || !strings.Contains(pyOut, "def bom_top()") {
		t.Fatalf("expected BOM line-1 Python symbol, got %q err=%v", pyOut, err)
	}

	bomMD := append([]byte{0xef, 0xbb, 0xbf}, []byte("# RealTop\n````markdown\n```python\n# InsideNested\n```\n````\n## RealAfter\n")...)
	bomMDPath := filepath.Join(dir, "nested.md")
	if err := os.WriteFile(bomMDPath, bomMD, 0o644); err != nil {
		t.Fatal(err)
	}
	mdOut, err := CodeOutline(dir, bomMDPath, OutlineOptions{}, anyPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(mdOut, "# RealTop") || !strings.Contains(mdOut, "## RealAfter") {
		t.Fatalf("missing markdown headings: %s", mdOut)
	}
	if strings.Contains(mdOut, "InsideNested") {
		t.Fatalf("nested fence leaked heading: %s", mdOut)
	}

	subDir := filepath.Join(dir, "sub")
	if err := os.Mkdir(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	dirLink := filepath.Join(dir, "dirlink")
	if err := os.Symlink(subDir, dirLink); err == nil {
		if _, _, err := outlineSingleFile(dir, dirLink, "dirlink", true); err == nil || !strings.Contains(err.Error(), "replaced by a link") {
			t.Fatalf("expected non-regular file error for dirlink in single-file parser, got %v", err)
		}
	}

	// Verify omitted count accounts for totalMatched when both MaxFiles and output size cap hit.
	bigDir := pathid.Canonical(t.TempDir())
	var funcs strings.Builder
	funcs.WriteString("package big\n\n")
	for j := 0; j < 25; j++ {
		fmt.Fprintf(&funcs, "func ExportedHandlerWithLongSignatureName%02d(argOne string, argTwo int) error { return nil }\n", j)
	}
	for i := 0; i < 65; i++ {
		name := filepath.Join(bigDir, fmt.Sprintf("f_%03d.go", i))
		if err := os.WriteFile(name, []byte(funcs.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	bigOut, err := CodeOutline(bigDir, bigDir, OutlineOptions{MaxFiles: 55}, anyPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(bigOut, "65 files matched, showing up to 55") || !strings.Contains(bigOut, "more files omitted due to output size limit") {
		t.Fatalf("unexpected big directory outline header/footer:\n%s", bigOut)
	}
	// Ensure more than 10 (65 - 55) files are counted when size limit stops before index 55.
	if strings.Contains(bigOut, "... 10 more files omitted due to output size limit") {
		t.Fatalf("omitted count did not include remaining files past MaxFiles:\n%s", bigOut)
	}
}

func TestCodeOutlineFindsWhatIsDefined(t *testing.T) {
	dir := pathid.Canonical(t.TempDir())
	for name, c := range map[string]struct {
		source string
		want   []string
	}{
		"a.py": {`"""Module.

def in_doc():
class InDoc:
"""
# It's a comment with """ in it
quote = '"""'
def one(sep="'''"):
    r'''Raw \''' still inside.
    def in_raw():
    '''; x = 1
class Two:
    text = """def on_one_line():"""
    def three(self): return "it's"
    def four(self):
        """Closed here."""
def five(): pass
`, []string{"def one", "class Two", "def three", "def four", "def five"}},
		"a.ts": {`function* gen() {}
async function *stream() {}
export const g = function () {}
const h = async function named(a) {}
const i = (a) => a
const functional = 1
functions()
class K {}
`, []string{"function* gen()", "async function *stream()", "export const g", "const h", "const i", "class K"}},
		"a.sh": {`foo() {
function bar {
function baz() {
function my-tool  {
echo function none {
}
`, []string{"function foo()", "function bar()", "function baz()", "function my-tool()"}},
		"a.rs": {`struct S;
impl S {
    pub fn new() -> S { S }
    async fn wait(&self) {}
    let fnord = 1;
}
fn main() {}
`, []string{"struct S", "impl S", "pub fn new()", "async fn wait(&self)", "fn main()"}},
	} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(c.source), 0o644); err != nil {
			t.Fatal(err)
		}
		text, err := CodeOutline(dir, path, OutlineOptions{}, anyPath)
		if err != nil {
			t.Fatal(err)
		}
		rows := strings.Split(text, "\n")[1:]
		if len(rows) != len(c.want) {
			t.Errorf("%s: want %d rows:\n%s", name, len(c.want), text)
			continue
		}
		for i, want := range c.want {
			if !strings.Contains(rows[i], want) {
				t.Errorf("%s: want %q in %q", name, want, rows[i])
			}
		}
	}
}
