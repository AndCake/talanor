// Command jsbuild builds the browser bundles of talanor's web modules
// without Node.js or npm:
//
//   - "lock" resolves web/deps.json against the npm registry and writes
//     web/deps.lock.json (exact versions, tarball URLs, integrity hashes);
//   - "fetch" downloads the locked packages into web/node_modules,
//     verifying every tarball's integrity;
//   - "build" (the default) fetches and bundles the entry points listed in
//     web/build.json with esbuild's Go API, and writes a license file for
//     the packages that ended up in each bundle.
//
// Run it from the repository root:
//
//	go -C tools/jsbuild run . [lock|fetch|build]
//
// The bundles are committed, so building the server needs only Go.
package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha1"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/evanw/esbuild/pkg/api"
)

const registry = "https://registry.npmjs.org/"

var (
	root   = flag.String("root", "../..", "repository root")
	client = &http.Client{Timeout: 2 * time.Minute}
)

func main() {
	log.SetFlags(0)
	flag.Parse()
	cmd := flag.Arg(0)
	if cmd == "" {
		cmd = "build"
	}
	web := filepath.Join(*root, "web")
	var err error
	switch cmd {
	case "lock":
		err = lock(web)
	case "fetch":
		err = fetch(web)
	case "build":
		if err = fetch(web); err == nil {
			err = build(web)
		}
	default:
		err = fmt.Errorf("unknown command %q (lock, fetch, build)", cmd)
	}
	if err != nil {
		log.Fatal("jsbuild: ", err)
	}
}

// --- lock ---

type depsFile struct {
	Dependencies map[string]string `json:"dependencies"`
	// DevDependencies are only used by the tests (never imported by a bundle).
	DevDependencies map[string]string `json:"devDependencies"`
}

type lockEntry struct {
	Name         string            `json:"name"`
	Version      string            `json:"version"`
	Resolved     string            `json:"resolved"`
	Integrity    string            `json:"integrity"`
	License      string            `json:"license,omitempty"`
	Dependencies map[string]string `json:"dependencies,omitempty"`
	Peers        map[string]string `json:"peerDependencies,omitempty"`
}

// lockFile maps install paths ("node_modules/a/node_modules/b") to packages.
type lockFile struct {
	Packages map[string]*lockEntry `json:"packages"`
}

type pkgVersion struct {
	Version          string            `json:"version"`
	Dependencies     map[string]string `json:"dependencies"`
	PeerDependencies map[string]string `json:"peerDependencies"`
	PeerMeta         map[string]struct {
		Optional bool `json:"optional"`
	} `json:"peerDependenciesMeta"`
	License any `json:"license"`
	Dist    struct {
		Tarball   string `json:"tarball"`
		Integrity string `json:"integrity"`
		Shasum    string `json:"shasum"`
	} `json:"dist"`
	Deprecated any `json:"deprecated"`
}

type pkgMeta struct {
	DistTags map[string]string      `json:"dist-tags"`
	Versions map[string]*pkgVersion `json:"versions"`
}

var metaCache = map[string]*pkgMeta{}

func getMeta(name string) (*pkgMeta, error) {
	if m, ok := metaCache[name]; ok {
		return m, nil
	}
	req, _ := http.NewRequest("GET", registry+strings.Replace(url.PathEscape(name), "%40", "@", 1), nil)
	// The full document: the abbreviated one lacks the license field.
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("%s: registry returned %s", name, resp.Status)
	}
	var m pkgMeta
	if err := json.NewDecoder(resp.Body).Decode(&m); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	metaCache[name] = &m
	return &m, nil
}

func pickVersion(name, spec string) (*pkgVersion, error) {
	m, err := getMeta(name)
	if err != nil {
		return nil, err
	}
	if tag, ok := m.DistTags[spec]; ok {
		spec = tag
	}
	r, err := parseRange(spec)
	if err != nil {
		return nil, fmt.Errorf("%s@%s: %w", name, spec, err)
	}
	var best *pkgVersion
	var bestV version
	for vs, pv := range m.Versions {
		v, err := parseVersion(vs)
		if err != nil || !r.satisfies(v) {
			continue
		}
		if best == nil || v.compare(bestV) > 0 {
			best, bestV = pv, v
		}
	}
	if best == nil {
		return nil, fmt.Errorf("no version of %s matches %q", name, spec)
	}
	return best, nil
}

func licenseString(l any) string {
	switch v := l.(type) {
	case string:
		return v
	case map[string]any:
		if t, ok := v["type"].(string); ok {
			return t
		}
	}
	return ""
}

// skipDep tells which dependencies are never needed in a browser bundle.
func skipDep(name string) bool { return strings.HasPrefix(name, "@types/") }

func lock(web string) error {
	var deps depsFile
	if err := readJSON(filepath.Join(web, "deps.json"), &deps); err != nil {
		return err
	}
	lf := lockFile{Packages: map[string]*lockEntry{}}
	type job struct{ parent, name, spec string }
	var queue []job
	for _, n := range sortedKeys(deps.Dependencies) {
		queue = append(queue, job{"", n, deps.Dependencies[n]})
	}
	for _, n := range sortedKeys(deps.DevDependencies) {
		queue = append(queue, job{"", n, deps.DevDependencies[n]})
	}
	// Breadth first, so shallow dependencies get the top-level slots.
	for len(queue) > 0 {
		j := queue[0]
		queue = queue[1:]
		r, err := parseRange(j.spec)
		if err != nil {
			return fmt.Errorf("%s@%s: %w", j.name, j.spec, err)
		}
		placed := false
		for _, dir := range lookupDirs(j.parent) {
			if e, ok := lf.Packages[dir+"node_modules/"+j.name]; ok {
				v, _ := parseVersion(e.Version)
				placed = r.satisfies(v)
				break
			}
		}
		if placed {
			continue
		}
		pv, err := pickVersion(j.name, j.spec)
		if err != nil {
			return err
		}
		key := "node_modules/" + j.name
		if _, taken := lf.Packages[key]; taken {
			key = j.parent + "node_modules/" + j.name // conflict: nest below the dependent
		}
		e := &lockEntry{Name: j.name, Version: pv.Version, Resolved: pv.Dist.Tarball, Integrity: pv.Dist.Integrity,
			License: licenseString(pv.License), Dependencies: map[string]string{}, Peers: map[string]string{}}
		if e.Integrity == "" && pv.Dist.Shasum != "" {
			e.Integrity = "sha1-" + pv.Dist.Shasum
		}
		for _, d := range sortedKeys(pv.Dependencies) {
			if skipDep(d) {
				continue
			}
			e.Dependencies[d] = pv.Dependencies[d]
			queue = append(queue, job{key + "/", d, pv.Dependencies[d]})
		}
		for p, spec := range pv.PeerDependencies {
			if !pv.PeerMeta[p].Optional {
				e.Peers[p] = spec
			}
		}
		lf.Packages[key] = e
		log.Printf("  %s@%s", key, e.Version)
	}
	// Peers are not installed automatically: they must be satisfied by the
	// packages listed in deps.json (otherwise e.g. yjs would be bundled twice).
	var problems []string
	for key, e := range lf.Packages {
		for p, spec := range e.Peers {
			r, _ := parseRange(spec)
			ok := false
			for _, dir := range lookupDirs(key + "/") {
				if pe, found := lf.Packages[dir+"node_modules/"+p]; found {
					v, _ := parseVersion(pe.Version)
					ok = r == nil || r.satisfies(v)
					break
				}
			}
			if !ok {
				problems = append(problems, fmt.Sprintf("%s needs peer %s@%s (add it to deps.json)", e.Name, p, spec))
			}
		}
	}
	if len(problems) > 0 {
		sort.Strings(problems)
		return errors.New(strings.Join(problems, "\n"))
	}
	if err := writeJSON(filepath.Join(web, "deps.lock.json"), lf); err != nil {
		return err
	}
	log.Printf("locked %d packages", len(lf.Packages))
	return nil
}

// lookupDirs lists where a package installed at parent ("node_modules/a/")
// finds its dependencies, nearest first, like Node's resolution.
func lookupDirs(parent string) []string {
	var dirs []string
	for p := parent; p != ""; {
		dirs = append(dirs, p)
		i := strings.LastIndex(strings.TrimSuffix(p, "/"), "node_modules/")
		if i <= 0 {
			break
		}
		p = p[:i]
	}
	return append(dirs, "")
}

// --- fetch ---

const stampFile = ".jsbuild-integrity"

func fetch(web string) error {
	var lf lockFile
	if err := readJSON(filepath.Join(web, "deps.lock.json"), &lf); err != nil {
		return fmt.Errorf("%w (run \"lock\" first)", err)
	}
	n := 0
	for _, key := range sortedKeys(lf.Packages) {
		e := lf.Packages[key]
		dir := filepath.Join(web, filepath.FromSlash(key))
		if b, err := os.ReadFile(filepath.Join(dir, stampFile)); err == nil && string(b) == e.Integrity {
			continue
		}
		if err := install(e, dir); err != nil {
			return fmt.Errorf("%s: %w", key, err)
		}
		n++
	}
	if n > 0 {
		log.Printf("fetched %d packages", n)
	}
	return nil
}

func install(e *lockEntry, dir string) error {
	resp, err := client.Get(e.Resolved)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("download returned %s", resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 200<<20))
	if err != nil {
		return err
	}
	if err := checkIntegrity(data, e.Integrity); err != nil {
		return err
	}
	// Keep nested node_modules (other packages) when reinstalling.
	if entries, err := os.ReadDir(dir); err == nil {
		for _, en := range entries {
			if en.Name() != "node_modules" {
				os.RemoveAll(filepath.Join(dir, en.Name()))
			}
		}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return err
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if h.Typeflag != tar.TypeReg && h.Typeflag != tar.TypeRegA {
			continue // directories are created as needed; links are ignored
		}
		// Strip the first component ("package/") and refuse escapes.
		name := path.Clean(h.Name)
		if i := strings.IndexByte(name, '/'); i >= 0 {
			name = name[i+1:]
		} else {
			continue
		}
		if name == "" || strings.HasPrefix(name, "../") || path.IsAbs(name) || strings.HasPrefix(name, "node_modules/") {
			continue
		}
		target := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
		if err != nil {
			return err
		}
		_, err = io.Copy(f, io.LimitReader(tr, 100<<20))
		f.Close()
		if err != nil {
			return err
		}
	}
	return os.WriteFile(filepath.Join(dir, stampFile), []byte(e.Integrity), 0o644)
}

func checkIntegrity(data []byte, integrity string) error {
	algo, want, ok := strings.Cut(integrity, "-")
	if !ok {
		return fmt.Errorf("unsupported integrity %q", integrity)
	}
	var got string
	switch algo {
	case "sha512":
		h := sha512.Sum512(data)
		got = base64.StdEncoding.EncodeToString(h[:])
	case "sha1":
		h := sha1.Sum(data)
		got = hex.EncodeToString(h[:])
	default:
		return fmt.Errorf("unsupported integrity algorithm %q", algo)
	}
	if got != want {
		return errors.New("integrity check failed")
	}
	return nil
}

// --- build ---

type buildFile struct {
	Bundles []struct {
		In  string `json:"in"`  // entry point, relative to web/
		Out string `json:"out"` // output file, relative to the repository root
	} `json:"bundles"`
}

func build(web string) error {
	var bf buildFile
	if err := readJSON(filepath.Join(web, "build.json"), &bf); err != nil {
		return err
	}
	for _, b := range bf.Bundles {
		out := filepath.Join(*root, filepath.FromSlash(b.Out))
		res := api.Build(api.BuildOptions{
			EntryPoints:       []string{filepath.Join(web, filepath.FromSlash(b.In))},
			Outfile:           out,
			Bundle:            true,
			Write:             true,
			Format:            api.FormatESModule,
			Platform:          api.PlatformBrowser,
			Target:            api.ES2020,
			MinifyWhitespace:  true,
			MinifySyntax:      true,
			MinifyIdentifiers: true,
			LegalComments:     api.LegalCommentsNone, // collected into the license file instead
			Charset:           api.CharsetUTF8,
			Metafile:          true,
			Define:            map[string]string{"process.env.NODE_ENV": `"production"`},
			LogLevel:          api.LogLevelWarning,
		})
		if len(res.Errors) > 0 {
			return fmt.Errorf("bundling %s failed", b.In)
		}
		if err := writeLicenses(web, res.Metafile, out+".LICENSES.txt"); err != nil {
			return err
		}
		st, _ := os.Stat(out)
		log.Printf("built %s (%d KiB)", b.Out, st.Size()/1024)
	}
	return nil
}

// writeLicenses collects the license texts of the packages in a bundle.
func writeLicenses(web, metafile, out string) error {
	var meta struct {
		Inputs map[string]any `json:"inputs"`
	}
	if err := json.Unmarshal([]byte(metafile), &meta); err != nil {
		return err
	}
	pkgs := map[string]bool{}
	for in := range meta.Inputs {
		in = filepath.ToSlash(in)
		i := strings.LastIndex(in, "node_modules/")
		if i < 0 {
			continue
		}
		rest := in[i+len("node_modules/"):]
		parts := strings.SplitN(rest, "/", 3)
		name := parts[0]
		if strings.HasPrefix(name, "@") && len(parts) > 1 {
			name += "/" + parts[1]
		}
		pkgs[in[:i]+"node_modules/"+name] = true
	}
	var buf strings.Builder
	buf.WriteString("Third-party software included in this bundle.\n")
	for _, dir := range sortedKeys(pkgs) {
		abs := filepath.FromSlash(dir) // esbuild reports paths relative to the working directory
		var pj struct {
			Name, Version string
			License       any
		}
		readJSON(filepath.Join(abs, "package.json"), &pj)
		fmt.Fprintf(&buf, "\n==============================================================================\n%s %s (%s)\n\n",
			pj.Name, pj.Version, licenseString(pj.License))
		text := ""
		if entries, err := os.ReadDir(abs); err == nil {
			for _, en := range entries {
				n := strings.ToLower(en.Name())
				if strings.HasPrefix(n, "license") || strings.HasPrefix(n, "licence") || strings.HasPrefix(n, "copying") {
					if b, err := os.ReadFile(filepath.Join(abs, en.Name())); err == nil {
						text = strings.TrimSpace(string(b))
						break
					}
				}
			}
		}
		if text == "" {
			text = "(no license file in the package; see its package.json)"
		}
		buf.WriteString(text + "\n")
	}
	return os.WriteFile(out, []byte(buf.String()), 0o644)
}

// --- helpers ---

func readJSON(file string, v any) error {
	b, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

func writeJSON(file string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(file, append(b, '\n'), 0o644)
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
