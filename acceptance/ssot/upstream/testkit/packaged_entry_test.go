package testkit

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// Packaged qualification changes the request transport, not the native fixture
// or its assertions. The production hosted door uses gate ci, whose ownership
// is one request per GATE_HOME. Lock just that request, so the two existing
// native scenarios can interleave without duplicating their warm state.
type packagedDoor struct {
	mu                         sync.Mutex
	entry, root, archive, node string
	archiveSHA, entrySHA       string
	files                      map[string]string
	request                    int
}

var qualifiedDoor *packagedDoor

func preparePackagedDoor() (*packagedDoor, error) {
	entry := os.Getenv("RR_RIGHTKIT_ENTRY")
	if entry == "" {
		if os.Getenv("RR_RIGHTKIT_ARCHIVE") != "" {
			return nil, fmt.Errorf("RR_RIGHTKIT_ARCHIVE requires RR_RIGHTKIT_ENTRY")
		}
		return nil, nil
	}
	archive := os.Getenv("RR_RIGHTKIT_ARCHIVE")
	if !filepath.IsAbs(entry) || !filepath.IsAbs(archive) || filepath.Base(entry) != "rightkit-gate.mjs" || filepath.Base(filepath.Dir(entry)) != "bin" {
		return nil, fmt.Errorf("packaged qualification needs absolute RR_RIGHTKIT_ENTRY=.../bin/rightkit-gate.mjs and RR_RIGHTKIT_ARCHIVE")
	}
	node := os.Getenv("RR_NODE_BIN")
	if node == "" {
		var err error
		node, err = exec.LookPath("node")
		if err != nil {
			return nil, fmt.Errorf("packaged qualification requires real Node: %w", err)
		}
	}
	node, err := filepath.Abs(node)
	if err != nil {
		return nil, err
	}
	d := &packagedDoor{entry: filepath.Clean(entry), root: filepath.Dir(filepath.Dir(entry)), archive: archive, node: node, files: map[string]string{}}
	raw, err := os.ReadFile(archive)
	if err != nil {
		return nil, err
	}
	d.archiveSHA = packagedDigest(raw)
	if expected := os.Getenv("RR_RIGHTKIT_ARCHIVE_SHA256"); expected != "" && expected != d.archiveSHA {
		return nil, fmt.Errorf("launcher archive differs from runner identity")
	}
	z, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("launcher archive: %w", err)
	}
	defer z.Close()
	tr := tar.NewReader(z)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		if h.Typeflag == tar.TypeDir {
			continue
		}
		if h.Typeflag != tar.TypeReg && h.Typeflag != tar.TypeRegA {
			return nil, fmt.Errorf("launcher archive contains an unsupported non-regular member: %s", h.Name)
		}
		if !strings.HasPrefix(h.Name, "package/") {
			return nil, fmt.Errorf("launcher archive member is outside package/: %s", h.Name)
		}
		rel := strings.TrimPrefix(h.Name, "package/")
		clean := filepath.Clean(filepath.FromSlash(rel))
		if rel == "" || filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(os.PathSeparator)) || strings.Contains(rel, "\\") {
			return nil, fmt.Errorf("unsafe launcher archive member: %s", h.Name)
		}
		key := filepath.ToSlash(clean)
		if _, exists := d.files[key]; exists {
			return nil, fmt.Errorf("duplicate launcher archive member: %s", h.Name)
		}
		hash := sha256.New()
		if _, err := io.Copy(hash, tr); err != nil {
			return nil, err
		}
		d.files[key] = hex.EncodeToString(hash.Sum(nil))
	}
	d.entrySHA = d.files["bin/rightkit-gate.mjs"]
	if d.entrySHA == "" {
		return nil, fmt.Errorf("launcher archive omits its actual bin/rightkit-gate.mjs entry")
	}
	if err := d.verifyPackage(); err != nil {
		return nil, err
	}
	fmt.Printf("RR_PACKAGED_ENTRY archive_sha256=%s entry_sha256=%s files=%d\n", d.archiveSHA, d.entrySHA, len(d.files))
	return d, nil
}

func packagedDigest(raw []byte) string {
	hash := sha256.Sum256(raw)
	return hex.EncodeToString(hash[:])
}

func (d *packagedDoor) verifyPackage() error {
	raw, err := os.ReadFile(d.archive)
	if err != nil || packagedDigest(raw) != d.archiveSHA {
		return fmt.Errorf("launcher archive changed or cannot be read: %v", err)
	}
	seen := map[string]bool{}
	err = filepath.WalkDir(d.root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(d.root, path)
		if err != nil {
			return err
		}
		name := filepath.ToSlash(rel)
		if !entry.Type().IsRegular() {
			return fmt.Errorf("unpacked launcher contains a non-regular file: %s", name)
		}
		expected, exists := d.files[name]
		if !exists {
			return fmt.Errorf("unpacked launcher file was not supplied by the archive: %s", name)
		}
		raw, err := os.ReadFile(path)
		if err != nil || packagedDigest(raw) != expected {
			return fmt.Errorf("unpacked launcher differs from archive at %s: %v", name, err)
		}
		seen[name] = true
		return nil
	})
	if err != nil {
		return err
	}
	if len(seen) != len(d.files) {
		return fmt.Errorf("unpacked launcher has %d of %d archive files", len(seen), len(d.files))
	}
	return nil
}

func (r *Rig) packagedRequest(to string, args ...string) (int, M) {
	r.T.Helper()
	d := r.Door
	d.mu.Lock()
	defer d.mu.Unlock()
	stage := to
	switch to {
	case "check", "preflight":
		stage = "preflight"
	case "b", "build", "compile":
		stage = "compile"
	case "ci", "ci-only":
	default:
		r.T.Fatalf("the actual packaged door has no --to %s entry; do not substitute a direct gate request", to)
	}
	commit := r.Git("rev-parse", "HEAD")
	command := []string{d.entry, "--to", stage, "--repo", r.Repo, "--commit", commit, "--json"}
	command = append(command, args...)
	c := exec.Command(d.node, command...)
	c.Dir = r.Repo
	env := make(map[string]string, len(r.Env)+3)
	for k, v := range r.Env {
		env[k] = v
	}
	env["GITHUB_ACTIONS"], env["GATE_HOME"], env["RK_GATE"] = "true", r.Home, r.Bin
	for k, v := range env {
		c.Env = append(c.Env, k+"="+v)
	}
	var stdout, stderr bytes.Buffer
	c.Stdout, c.Stderr = &stdout, &stderr
	start := time.Now()
	err := c.Run()
	code := 0
	if err != nil {
		if exit, ok := err.(*exec.ExitError); ok {
			code = exit.ExitCode()
		} else {
			r.T.Fatalf("start actual packaged launcher: %v", err)
		}
	}
	r.phase("packaged."+stage, start)
	d.request++
	evidence := M{"archive": d.archive, "archive_sha256": d.archiveSHA, "entry": d.entry, "entry_sha256": d.entrySHA,
		"node": d.node, "command": command, "repository": r.Repo, "commit": commit, "gate": r.Bin,
		"exit_code": code, "stdout": stdout.String(), "stderr": stderr.String(), "wall_seconds": time.Since(start).Seconds()}
	dir := filepath.Join(os.Getenv("RR_RUN_DIR"), "packaged-entry")
	raw, marshalErr := json.MarshalIndent(evidence, "", "  ")
	Assert(r.T, marshalErr == nil && os.MkdirAll(dir, 0o755) == nil, "prepare actual packaged-request evidence: %v", marshalErr)
	path := filepath.Join(dir, fmt.Sprintf("request-%03d.json", d.request))
	Assert(r.T, os.WriteFile(path, append(raw, '\n'), 0o644) == nil, "write packaged request evidence: %s", path)
	code, reply := r.decodeReply(code, stdout.String(), stderr.String(), append([]string{"ci", r.Repo, "--to", to}, args...))
	door, ok := reply["door"].(map[string]any)
	Assert(r.T, ok, "actual packaged reply omitted door metadata: %v; evidence %s", reply, path)
	samePath := filepath.Clean(Text(door, "engine_path")) == filepath.Clean(r.Bin)
	if runtime.GOOS == "windows" {
		samePath = strings.EqualFold(filepath.Clean(Text(door, "engine_path")), filepath.Clean(r.Bin))
	}
	Assert(r.T, samePath && Text(door, "stage") == stage && door["exit_code"] == float64(code),
		"packaged entry identity/outcome differs: %v; evidence %s", door, path)
	Assert(r.T, Text(door, "engine_sha256") == os.Getenv("RR_GATE_SHA256"), "packaged entry ran a different engine: %v", door)
	if expected := os.Getenv("RR_CANDIDATE_SHA"); expected != "" {
		Assert(r.T, Text(door, "engine_commit") == expected, "packaged entry engine commit differs: %v", door)
	}
	Assert(r.T, Text(reply, "commit") == commit, "packaged request lost selected commit: %v", reply)
	return code, reply
}
