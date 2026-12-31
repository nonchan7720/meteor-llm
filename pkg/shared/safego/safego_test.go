package safego

import (
	"bytes"
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

const asProgram = "SAFEGO_TEST_AS_PROGRAM"

type logged struct{}

func (logged) String() string { panic("the secret plan of the log") }

func TestMain(m *testing.M) {
	// no level of the log hides a panic
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError + 4})))
	switch os.Getenv(asProgram) {
	case "":
		os.Exit(m.Run())
	case "Go":
		Go(func() { panic("the secret plan") })
	case "Guarded":
		var wg sync.WaitGroup
		wg.Go(Guarded(func() { panic(fmt.Errorf("the secret plan")) }))
	}
	select {}
}

// A panic goes to the log and nowhere else, and ends the process as one the runtime sees does.
func TestPanicEndsTheProcess(t *testing.T) {
	t.Parallel()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, how := range []string{"Go", "Guarded"} {
		var out bytes.Buffer
		program := exec.CommandContext(t.Context(), self)
		program.Env = append(os.Environ(), asProgram+"="+how)
		program.Stdout, program.Stderr = &out, &out
		_ = program.Run()
		if code := program.ProcessState.ExitCode(); code != exitCode {
			t.Errorf("%s: exit code %d", how, code)
		}
		if s := out.String(); strings.Count(s, "\n") != 1 || strings.Count(s, "the secret plan") != 1 || !strings.HasPrefix(s, "{") ||
			!strings.Contains(s, "safego.TestMain.func") || !strings.Contains(s, "safego_test.go:") {
			t.Errorf("%s: %s", how, s)
		}
	}
}

func TestReportThatPanics(t *testing.T) { //nolint:paralleltest // sets the default log
	before := slog.Default()
	defer slog.SetDefault(before)
	slog.SetDefault(slog.New(panics{before.Handler()}))
	var out bytes.Buffer
	report(&out, logged{})
	if want := "a goroutine panicked (safego.logged), and logging it did too (string)\n"; out.String() != want {
		t.Errorf("%q", out.String())
	}
}

func TestNoPanic(t *testing.T) {
	t.Parallel()
	done := make(chan struct{}, 2)
	Go(func() { done <- struct{}{} })
	Go(func() {
		defer func() { done <- struct{}{} }()
		runtime.Goexit() // as a test's FailNow does: no panic
	})
	<-done
	<-done
}

// Every goroutine of the program is started through this package, but for those of the libraries.
func TestNoBareGoroutine(t *testing.T) {
	t.Parallel()
	seen := 0
	for _, root := range []string{"../../../pkg", "../../../cmd"} {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if d.Name() == "safego" || d.Name() == "ent" || d.Name() == "testdata" {
					return fs.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			files := token.NewFileSet()
			f, err := parser.ParseFile(files, path, nil, parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			started, bare := goroutines(f)
			seen += started
			for _, at := range bare {
				t.Errorf("%s: start the goroutine with safego.Go, or what it runs with safego.Guarded", files.Position(at))
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if seen < 10 {
		t.Errorf("only %d goroutines found", seen)
	}
}

func TestGoroutines(t *testing.T) {
	t.Parallel()
	f, err := parser.ParseFile(token.NewFileSet(), "x.go", `package x
func x() {
	go f()
	go func() {}()
	wg.Go(f)
	time.AfterFunc(1, f)
	context.AfterFunc(ctx, f)
	safego.Go(f)
	wg.Go(safego.Guarded(f))
	time.AfterFunc(1, safego.Guarded(f))
	m.Go(ctx, f)
}`, 0)
	if err != nil {
		t.Fatal(err)
	}
	if started, bare := goroutines(f); started != 8 || len(bare) != 5 {
		t.Errorf("%d started, %d bare", started, len(bare))
	}
}

// goroutines counts what starts a goroutine in f, and says where one is not guarded.
func goroutines(f *ast.File) (started int, bare []token.Pos) {
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.GoStmt:
			started++
			bare = append(bare, n.Pos())
		case *ast.CallExpr:
			called, ok := n.Fun.(*ast.SelectorExpr)
			// a Go of one argument is that of a WaitGroup or an errgroup; callback.Manager's takes a context
			if !ok || len(n.Args) == 0 || called.Sel.Name != "AfterFunc" && (called.Sel.Name != "Go" || len(n.Args) != 1) {
				return true
			}
			started++
			if !of(called, "safego", "Go") && !guarded(n.Args[len(n.Args)-1]) {
				bare = append(bare, n.Pos())
			}
		}
		return true
	})
	return started, bare
}

func guarded(arg ast.Expr) bool {
	call, ok := arg.(*ast.CallExpr)
	if !ok {
		return false
	}
	called, ok := call.Fun.(*ast.SelectorExpr)
	return ok && of(called, "safego", "Guarded")
}

func of(s *ast.SelectorExpr, pkg, name string) bool {
	x, ok := s.X.(*ast.Ident)
	return ok && x.Name == pkg && s.Sel.Name == name
}

type panics struct{ slog.Handler }

func (panics) Handle(ctx context.Context, r slog.Record) error { panic(fmt.Sprint(logged{})) }
