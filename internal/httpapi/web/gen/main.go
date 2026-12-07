// Command gen prepares the admin web assets. Run it from the repository root.
//
//	go run ./internal/httpapi/web/gen fmt          normalise the HTML templates in place
//	go run ./internal/httpapi/web/gen fmt -check   fail when a template is not normalised
//	go run ./internal/httpapi/web/gen dist         write the release assets to internal/httpapi/web/dist
//
// dist minifies static/ with a pinned build-time tool (it is downloaded by `go run`, is not a
// dependency of this module and never ends up in the binary) and copies the templates unchanged
// (they are already compact: minifying them would save under 1%). The result is embedded only by builds with the minassets tag (make build, the Dockerfile).
package main

import (
	"context"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/NoobforAl/alert-relay/internal/httpapi/web/webfmt"
)

// minifyVersion is the pinned release of github.com/tdewolff/minify/v2 used for CSS, JS and SVG.
const minifyVersion = "v2.25.0"

const webDir = "internal/httpapi/web"

func main() {
	if len(os.Args) < 2 {
		fail("usage: gen fmt [-check] | gen dist")
	}
	var err error
	switch os.Args[1] {
	case "fmt":
		err = runFmt(os.Args[2:])
	case "dist":
		err = runDist(os.Args[2:])
	default:
		err = fmt.Errorf("unknown command %q", os.Args[1])
	}
	if err != nil {
		fail(err.Error())
	}
}

func fail(msg string) {
	fmt.Fprintln(os.Stderr, "gen:", msg)
	os.Exit(1)
}

// runFmt normalises every template, or with -check only reports the ones that would change.
func runFmt(args []string) error {
	fs := flag.NewFlagSet("fmt", flag.ContinueOnError)
	check := fs.Bool("check", false, "report templates that need formatting and exit 1, change nothing")
	dir := fs.String("dir", filepath.Join(webDir, "templates"), "template directory")
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("parse flags: %w", err)
	}
	files, err := filepath.Glob(filepath.Join(*dir, "*.html"))
	if err != nil {
		return fmt.Errorf("list templates: %w", err)
	}
	var dirty []string
	for _, f := range files {
		b, err := os.ReadFile(f) // #nosec G304 -- f comes from walking the repository's own static directory
		if err != nil {
			return fmt.Errorf("read %s: %w", f, err)
		}
		want := webfmt.Normalize(string(b))
		if want == string(b) {
			continue
		}
		dirty = append(dirty, f)
		if !*check {
			if err := os.WriteFile(f, []byte(want), 0o644); err != nil { // #nosec G306 G703 -- a source file in the repository, not a secret; the path comes from our own directory walk
				return fmt.Errorf("write %s: %w", f, err)
			}
		}
	}
	if *check && len(dirty) > 0 {
		return fmt.Errorf("templates need formatting (run make fmt-web):\n  %s", strings.Join(dirty, "\n  "))
	}
	return nil
}

// runDist writes the minified static files and a copy of the templates.
func runDist(args []string) error {
	flags := flag.NewFlagSet("dist", flag.ContinueOnError)
	out := flags.String("out", filepath.Join(webDir, "dist"), "output directory")
	if err := flags.Parse(args); err != nil {
		return fmt.Errorf("parse flags: %w", err)
	}
	if err := removeAll(*out); err != nil {
		return err
	}
	staticOut := filepath.Join(*out, "static")
	if err := os.MkdirAll(staticOut, 0o755); err != nil { // #nosec G301 -- build output, not a secret
		return fmt.Errorf("create %s: %w", staticOut, err)
	}
	staticIn := filepath.Join(webDir, "static")
	cmd := exec.CommandContext(context.Background(), "go", "run", "github.com/tdewolff/minify/v2/cmd/minify@"+minifyVersion, "-r", "-o", staticOut+string(filepath.Separator), staticIn+string(filepath.Separator)) // #nosec G204 -- fixed arguments and a pinned tool version, no user input
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("minify: %w", err)
	}
	// Every source file must have come out, and every JS file must still parse.
	ins, err := os.ReadDir(staticIn)
	if err != nil {
		return fmt.Errorf("read %s: %w", staticIn, err)
	}
	for _, e := range ins {
		if e.IsDir() {
			continue
		}
		dst := filepath.Join(staticOut, e.Name())
		if fi, statErr := os.Stat(dst); statErr != nil || fi.Size() == 0 {
			return fmt.Errorf("minify did not write %s", dst)
		}
		if strings.HasSuffix(e.Name(), ".js") {
			if err = nodeCheck(dst); err != nil {
				return err
			}
		}
	}
	tplOut := filepath.Join(*out, "templates")
	if err = os.MkdirAll(tplOut, 0o755); err != nil { // #nosec G301 -- build output, not a secret
		return fmt.Errorf("create %s: %w", tplOut, err)
	}
	tplFiles, err := fs.Glob(os.DirFS(filepath.Join(webDir, "templates")), "*.html")
	if err != nil {
		return fmt.Errorf("list templates: %w", err)
	}
	for _, name := range tplFiles {
		b, err := os.ReadFile(filepath.Join(webDir, "templates", name)) // #nosec G304 -- name comes from the repository's own template directory
		if err != nil {
			return fmt.Errorf("read template %s: %w", name, err)
		}
		if err := os.WriteFile(filepath.Join(tplOut, name), []byte(string(b)), 0o644); err != nil { // #nosec G306 G703 -- build output, not a secret; the name comes from our own template directory
			return fmt.Errorf("write template %s: %w", name, err)
		}
	}
	return report(staticIn, staticOut)
}

// removeAll deletes a directory tree. On Windows a file watcher (live reload, an indexer) can hold a
// file for a moment, so it tries a few times before it gives up.
func removeAll(dir string) error {
	var err error
	for range 10 {
		if err = os.RemoveAll(dir); err == nil {
			return nil
		}
		time.Sleep(300 * time.Millisecond)
	}
	return fmt.Errorf("remove %s: %w", dir, err)
}

// nodeCheck runs `node --check` on a minified script when Node is installed; without Node the
// scripts are still covered by the Playwright audits.
func nodeCheck(path string) error {
	node, err := exec.LookPath("node")
	if err != nil {
		return nil //nolint:nilerr // optional check
	}
	if out, err := exec.CommandContext(context.Background(), node, "--check", path).CombinedOutput(); err != nil { // #nosec G204 -- fixed arguments, the path is a file this generator just wrote
		return fmt.Errorf("minified script does not parse: %s\n%s", path, out)
	}
	return nil
}

// report prints the before and after size of the static files.
func report(in, out string) error {
	var a, b int64
	ents, err := os.ReadDir(in)
	if err != nil {
		return fmt.Errorf("read %s: %w", in, err)
	}
	for _, e := range ents {
		if e.IsDir() {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			return fmt.Errorf("stat %s: %w", e.Name(), err)
		}
		a += fi.Size()
		if fo, err := os.Stat(filepath.Join(out, e.Name())); err == nil {
			b += fo.Size()
		}
	}
	_, _ = fmt.Fprintf(os.Stdout, "static: %d -> %d bytes\n", a, b)
	return nil
}
