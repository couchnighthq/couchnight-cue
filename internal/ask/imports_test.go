package ask

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// Cue answers asks only from the results the app posts. The ask code must
// not be able to call Silo, including the host's catalog calls that ignore a
// profile's limits, so it imports no HTTP client and no host client.
func TestAskCodeHasNoSiloClient(t *testing.T) {
	forbidden := []string{
		"net",
		"net/http",
		"net/rpc",
		"google.golang.org/grpc",
		// runtime.Host() and runtimedefault hand out the Silo host client.
		"github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/runtime",
		"github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/runtimedefault",
		"github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/runtimehost",
		"github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/httpclient",
	}
	// pluginv1 is allowed for the request and response types, but not its
	// host client constructors.
	forbiddenCalls := []string{"NewRuntimeHostClient", "NewHttpRoutesClient"}

	for _, dir := range []string{".", "../routes"} {
		files, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		for _, path := range files {
			if strings.HasSuffix(path, "_test.go") {
				continue
			}
			f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
			if err != nil {
				t.Fatal(err)
			}
			for _, imp := range f.Imports {
				p, _ := strconv.Unquote(imp.Path.Value)
				for _, bad := range forbidden {
					if p == bad || strings.HasPrefix(p, bad+"/") {
						t.Errorf("%s imports %s", path, p)
					}
				}
			}
			src, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			for _, call := range forbiddenCalls {
				if strings.Contains(string(src), call) {
					t.Errorf("%s uses %s", path, call)
				}
			}
		}
	}
}
