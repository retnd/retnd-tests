package incremental_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

type result struct {
	argv   []string
	code   int
	stdout string
	stderr string
}

func (r result) String() string {
	return "$ retnd " + strings.Join(r.argv, " ") + "\nexit " + strconv.Itoa(r.code) + "\n--- stdout\n" + r.stdout + "\n--- stderr\n" + r.stderr
}

func (r result) both() string {
	return r.stdout + "\n" + r.stderr
}

type deployment struct {
	t      *testing.T
	bin    string
	root   string
	config string
	state  string
	env    map[string]string
}

func newDeployment(t *testing.T, bin, root string) *deployment {
	t.Helper()
	for _, dir := range []string{"config", "state", "backups", "sources"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return &deployment{
		t:      t,
		bin:    bin,
		root:   root,
		config: filepath.Join(root, "config", "config.yaml"),
		state:  filepath.Join(root, "state", "state.db"),
		env:    map[string]string{},
	}
}

func (d *deployment) path(parts ...string) string {
	return filepath.Join(append([]string{d.root}, parts...)...)
}

func (d *deployment) environ(extra map[string]string) []string {
	var out []string
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "RETND_INCREMENTAL_ENGINE=") || strings.HasPrefix(kv, "RETND_API_") {
			continue
		}
		out = append(out, kv)
	}
	for k, v := range d.env {
		out = append(out, k+"="+v)
	}
	for k, v := range extra {
		out = append(out, k+"="+v)
	}
	return out
}

func (d *deployment) retndEnv(extra map[string]string, args ...string) result {
	d.t.Helper()
	argv := append(append([]string{}, args...), "--config", d.config)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, d.bin, argv...)
	cmd.Dir = d.root
	cmd.Env = d.environ(extra)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	r := result{argv: argv, stdout: stdout.String(), stderr: stderr.String()}
	var exit *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &exit):
		r.code = exit.ExitCode()
	default:
		d.t.Fatalf("running %v: %v", argv, err)
	}
	return r
}

func (d *deployment) retnd(args ...string) result {
	d.t.Helper()
	return d.retndEnv(nil, args...)
}

func (d *deployment) must(args ...string) result {
	d.t.Helper()
	r := d.retnd(args...)
	if r.code != 0 {
		d.t.Fatalf("expected exit 0\n%s", r)
	}
	return r
}

func (d *deployment) daemonFor(wait time.Duration) result {
	d.t.Helper()
	argv := []string{"daemon", "--config", d.config}
	cmd := exec.Command(d.bin, argv...)
	cmd.Dir = d.root
	cmd.Env = d.environ(nil)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		d.t.Fatal(err)
	}
	time.Sleep(wait)
	_ = cmd.Process.Signal(syscall.SIGTERM)
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-done:
	case <-time.After(time.Minute):
		_ = cmd.Process.Kill()
		<-done
		d.t.Fatalf("the daemon did not stop within a minute of SIGTERM\n%s", stderr.String())
	}
	return result{argv: argv, code: cmd.ProcessState.ExitCode(), stdout: stdout.String(), stderr: stderr.String()}
}

type snapshotRun struct {
	RunID                  string `json:"run_id"`
	SnapshotID             string `json:"snapshot_id"`
	Phase                  string `json:"phase"`
	Engine                 string `json:"engine"`
	LastKnownGood          bool   `json:"last_known_good"`
	VerificationStatus     string `json:"verification_status"`
	SourceBytesRead        *int64 `json:"source_bytes_read"`
	RepositoryBytesWritten *int64 `json:"repository_bytes_written"`
	ContentReusedBytes     *int64 `json:"content_reused_bytes"`
}

func (d *deployment) snapshots(set string) []snapshotRun {
	d.t.Helper()
	r := d.must("snapshot", "list", set, "--json")
	var body struct {
		Snapshots []snapshotRun `json:"snapshots"`
	}
	if err := json.Unmarshal([]byte(r.stdout), &body); err != nil {
		d.t.Fatalf("snapshot list --json is not the ListSnapshotsResponse: %v\n%s", err, r)
	}
	return body.Snapshots
}

func succeeded(runs []snapshotRun) []snapshotRun {
	var out []snapshotRun
	for _, r := range runs {
		if r.Phase == "SUCCESS" {
			out = append(out, r)
		}
	}
	return out
}

type retentionVerdict struct {
	Action     string `json:"action"`
	RunID      string `json:"run_id"`
	SnapshotID string `json:"snapshot_id"`
}

func (d *deployment) retentionPreview(set string) []retentionVerdict {
	d.t.Helper()
	r := d.must("snapshot", "retention", set, "--json")
	var body struct {
		Verdicts []retentionVerdict `json:"verdicts"`
	}
	if err := json.Unmarshal([]byte(r.stdout), &body); err != nil {
		d.t.Fatalf("snapshot retention --json is not the SnapshotRetentionResponse: %v\n%s", err, r)
	}
	return body.Verdicts
}

type maintenanceRecord struct {
	Domain     string `json:"domain"`
	Owner      string `json:"owner"`
	LastFullAt string `json:"last_full_at"`
	Runs       int    `json:"runs"`
	Failures   int    `json:"failures"`
	Scheduled  bool   `json:"scheduled"`
}

func (d *deployment) maintenance(domain string) maintenanceRecord {
	d.t.Helper()
	r := d.must("repository", "maintenance", domain, "--json")
	var body maintenanceRecord
	if err := json.Unmarshal([]byte(r.stdout), &body); err != nil {
		d.t.Fatalf("repository maintenance --json is not the RepositoryMaintenance object: %v\n%s", err, r)
	}
	return body
}

func (d *deployment) artifactNames() []string {
	d.t.Helper()
	r := d.must("artifacts")
	var names []string
	for _, line := range strings.Split(r.stdout, "\n") {
		fields := strings.Fields(line)
		if len(fields) > 1 && strings.Count(fields[0], "/") >= 2 {
			names = append(names, fields[0])
		}
	}
	sort.Strings(names)
	return names
}

func (d *deployment) uuidOf(set string) string {
	d.t.Helper()
	raw, err := os.ReadFile(d.config)
	if err != nil {
		d.t.Fatal(err)
	}
	id := set[strings.Index(set, "/")+1:]
	lines := strings.Split(string(raw), "\n")
	for i, line := range lines {
		if strings.TrimSpace(line) != "- id: "+id {
			continue
		}
		for _, next := range lines[i+1:] {
			trimmed := strings.TrimSpace(next)
			if strings.HasPrefix(trimmed, "- id: ") {
				break
			}
			if strings.HasPrefix(trimmed, "uuid: ") {
				return strings.TrimSpace(strings.TrimPrefix(trimmed, "uuid: "))
			}
		}
	}
	d.t.Fatalf("%s carries no uuid for %s", d.config, set)
	return ""
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func noise(seed byte, n int) string {
	b := make([]byte, n)
	x := uint32(seed)*2654435761 + 1
	for i := range b {
		x ^= x << 13
		x ^= x >> 17
		x ^= x << 5
		b[i] = byte(x)
	}
	return string(b)
}

func copyTree(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.WalkDir(src, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, path)
		target := filepath.Join(dst, rel)
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return os.MkdirAll(target, info.Mode().Perm()|0o700)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, raw, info.Mode().Perm())
	})
	if err != nil {
		t.Fatalf("copying %s to %s: %v", src, dst, err)
	}
}

func treeOf(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		if rel == "." {
			return nil
		}
		if entry.IsDir() {
			out[filepath.ToSlash(rel)+"/"] = ""
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		out[filepath.ToSlash(rel)] = string(raw)
		return nil
	})
	if err != nil {
		t.Fatalf("reading %s: %v", root, err)
	}
	return out
}

func sameTree(t *testing.T, what, want, got string) {
	t.Helper()
	w, g := treeOf(t, want), treeOf(t, got)
	var problems []string
	for path, body := range w {
		other, ok := g[path]
		switch {
		case !ok:
			problems = append(problems, "missing "+path)
		case other != body:
			problems = append(problems, "differs "+path)
		}
	}
	for path := range g {
		if _, ok := w[path]; !ok {
			problems = append(problems, "extra "+path)
		}
	}
	sort.Strings(problems)
	if len(problems) > 0 {
		t.Errorf("%s is not the tree it was taken from, byte for byte (%s against %s):\n  %s", what, got, want, strings.Join(problems, "\n  "))
	}
}
