package platform

import (
	"bufio"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestMaxBytesReader_TheAnswerDoesNotWaitForTheRestOfTheBody: a client that
// announced a long body, sent one byte past the limit and then nothing is
// answered at once and disconnected, whatever status the handler chose, and
// behind the request middleware as without it.
func TestMaxBytesReader_TheAnswerDoesNotWaitForTheRestOfTheBody(t *testing.T) {
	const limit = 1024
	for _, wrapped := range []bool{false, true} {
		for _, status := range []int{http.StatusRequestEntityTooLarge, http.StatusBadRequest} {
			t.Run(fmt.Sprintf("behind the middleware %v, answering %d", wrapped, status), func(t *testing.T) {
				var h http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if _, err := io.ReadAll(MaxBytesReader(w, r.Body, limit)); err != nil {
						w.WriteHeader(status)
					}
				})
				if wrapped {
					h = newTelemetryRig("/hook").wrap(h)
				}
				srv := httptest.NewServer(h)
				defer srv.Close()
				conn, err := net.Dial("tcp", srv.Listener.Addr().String())
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = conn.Close() }()
				if _, err := io.WriteString(conn, "POST /hook HTTP/1.1\r\nHost: narvi.test\r\nContent-Length: 100000\r\n\r\n"+strings.Repeat("x", limit+1)); err != nil {
					t.Fatal(err)
				}
				// Reached only when the answer is held.
				if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
					t.Fatal(err)
				}
				resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
				if err != nil {
					t.Fatalf("no answer while the rest of the body is awaited: %v", err)
				}
				defer func() { _ = resp.Body.Close() }()
				if resp.StatusCode != status || !resp.Close {
					t.Errorf("answered %d, connection closing %v, want %d and closing", resp.StatusCode, resp.Close, status)
				}
			})
		}
	}
}

// TestHandlersLimitABodyWithThisPackagesReader keeps http.MaxBytesReader
// out of the handlers: given the writer a middleware wrapped, it holds the
// answer (MaxBytesReader's doc comment). A nil writer, a body read outside
// a request, is the one use left to it.
func TestHandlersLimitABodyWithThisPackagesReader(t *testing.T) {
	uses := 0
	for _, root := range []string{"../adapters/inbound", "../app", "../../controlplane"} {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			ast.Inspect(file, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok || sel.Sel.Name != "MaxBytesReader" || len(call.Args) != 3 {
					return true
				}
				pkg, _ := sel.X.(*ast.Ident)
				writer, _ := call.Args[0].(*ast.Ident)
				switch {
				case pkg != nil && pkg.Name == "platform":
					uses++
				case writer == nil || writer.Name != "nil":
					t.Errorf("%s: limit a request's body with platform.MaxBytesReader, not net/http's", fset.Position(call.Pos()))
				}
				return true
			})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if uses < 40 {
		t.Errorf("found %d uses of platform.MaxBytesReader, want at least 40: the scan no longer sees them", uses)
	}
}
