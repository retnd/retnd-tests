package encryption_test

import (
	"bytes"
	"context"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

type result struct {
	code   int
	stdout string
	stderr string
}

func (r result) both() string { return r.stdout + r.stderr }

type deployment struct {
	t          *testing.T
	work       string
	a, b       *minio
	config     string
	keyFiles   []string
	transcript lockedBuffer
}

func newDeployment(t *testing.T) *deployment {
	t.Helper()
	root := filepath.Join(repoRoot, ".work")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatalf("creating %s: %v", root, err)
	}
	work, err := os.MkdirTemp(root, "encryption-")
	if err != nil {
		t.Fatalf("creating a work directory: %v", err)
	}
	if os.Getenv("RETND_KEEP_WORK") == "" {
		t.Cleanup(func() { _ = os.RemoveAll(work) })
	} else {
		t.Cleanup(func() { t.Logf("work directory kept at %s", work) })
	}
	d := &deployment{t: t, work: work, a: startMinIO(t, "bucket-a"), b: startMinIO(t, "bucket-b")}
	for _, dir := range []string{"remote", "local"} {
		if err := os.MkdirAll(filepath.Join(work, dir, "production", "pg"), 0o755); err != nil {
			t.Fatalf("creating %s: %v", dir, err)
		}
	}
	d.writeCredentials("a", d.a)
	d.writeCredentials("b", d.b)
	d.config = filepath.Join(work, "config.yaml")
	d.writeConfig()
	t.Cleanup(d.assertNoKeyMaterialAnywhere)
	return d
}

func (d *deployment) writeCredentials(name string, m *minio) {
	d.t.Helper()
	body := "[default]\naws_access_key_id = " + m.user + "\naws_secret_access_key = " + m.password + "\n"
	if err := os.WriteFile(filepath.Join(d.work, name+".creds"), []byte(body), 0o600); err != nil {
		d.t.Fatalf("writing the credentials file: %v", err)
	}
}

func (d *deployment) writeConfig() {
	d.t.Helper()
	body := fmt.Sprintf(`poll_interval: 15m
state:
  database: %[1]s/state.db
storage_mediums:
  - id: store_a
    type: s3
    bucket: %[2]s
    region: us-east-1
    endpoint: %[3]s
    credentials:
      file: %[1]s/a.creds
  - id: store_b
    type: s3
    bucket: %[4]s
    region: us-east-1
    endpoint: %[5]s
    credentials:
      file: %[1]s/b.creds
sources:
  - id: production
    backup_sets:
      - id: pg
        remote: {type: local}
        remote_path: %[1]s/remote/production/pg
        local_path: %[1]s/local/production/pg
        include: ["*.dump"]
        completion: {strategy: rename}
        stale_after: 30h
        validation: {hash: sha256}
retention:
  timezone: UTC
  week_starts_on: monday
  tiers:
    - {name: daily, granularity: day, keep: 7, medium: store_a}
`, d.work, d.a.bucket, d.a.endpoint, d.b.bucket, d.b.endpoint)
	if err := os.WriteFile(d.config, []byte(body), 0o600); err != nil {
		d.t.Fatalf("writing the config: %v", err)
	}
}

func (d *deployment) key(name string) string {
	d.t.Helper()
	path := writeAgeIdentity(d.t, filepath.Join(d.work, "keys"), name)
	d.keyFiles = append(d.keyFiles, path)
	return path
}

func (d *deployment) backup(name string, daysAgo int) {
	d.t.Helper()
	body := make([]byte, 8192)
	rand.New(rand.NewSource(int64(len(name)*7919 + daysAgo))).Read(body)
	path := filepath.Join(d.work, "remote", "production", "pg", name)
	if err := os.WriteFile(path, body, 0o644); err != nil {
		d.t.Fatalf("writing %s: %v", path, err)
	}
	at := time.Now().Add(-time.Duration(daysAgo)*24*time.Hour - time.Hour)
	if err := os.Chtimes(path, at, at); err != nil {
		d.t.Fatalf("setting the time of %s: %v", path, err)
	}
}

func commandEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "AWS_") {
			continue
		}
		env = append(env, kv)
	}
	return append(env, "TZ=UTC", "LC_ALL=C")
}

func (d *deployment) command(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, build.CLI, append(append([]string{}, args...), "--config", d.config)...)
	cmd.Env = commandEnv()
	cmd.Dir = d.work
	return cmd
}

func exitCode(t *testing.T, args []string, err error) int {
	t.Helper()
	if err == nil {
		return 0
	}
	exit, ok := err.(*exec.ExitError)
	if !ok {
		t.Fatalf("retnd %s: %v", strings.Join(args, " "), err)
	}
	return exit.ExitCode()
}

func (d *deployment) retnd(args ...string) result {
	d.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	var stdout, stderr bytes.Buffer
	cmd := d.command(ctx, args...)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	d.transcript.Write(stdout.Bytes())
	d.transcript.Write(stderr.Bytes())
	return result{code: exitCode(d.t, args, err), stdout: stdout.String(), stderr: stderr.String()}
}

func (d *deployment) must(args ...string) result {
	d.t.Helper()
	r := d.retnd(args...)
	if r.code != 0 {
		d.t.Fatalf("retnd %s exited %d\nstdout:\n%s\nstderr:\n%s", strings.Join(args, " "), r.code, r.stdout, r.stderr)
	}
	return r
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

func (d *deployment) retndInterruptedAfter(marker string, settle time.Duration, afterSignal func(), args ...string) result {
	d.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	var stdout, stderr lockedBuffer
	cmd := d.command(ctx, args...)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Start(); err != nil {
		d.t.Fatalf("starting retnd %s: %v", strings.Join(args, " "), err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	deadline := time.After(90 * time.Second)
	for !strings.Contains(stdout.String()+stderr.String(), marker) {
		select {
		case err := <-done:
			d.t.Fatalf("retnd %s ended (%v) before it printed %q:\n%s%s", strings.Join(args, " "), err, marker, stdout.String(), stderr.String())
		case <-deadline:
			_ = cmd.Process.Kill()
			d.t.Fatalf("retnd %s never printed %q:\n%s%s", strings.Join(args, " "), marker, stdout.String(), stderr.String())
		case <-time.After(100 * time.Millisecond):
		}
	}
	time.Sleep(settle)
	if err := cmd.Process.Signal(syscall.SIGINT); err != nil {
		d.t.Fatalf("interrupting retnd: %v", err)
	}
	afterSignal()
	var err error
	select {
	case err = <-done:
	case <-time.After(60 * time.Second):
		_ = cmd.Process.Kill()
		d.t.Fatalf("retnd %s did not stop within 60s of SIGINT:\n%s%s", strings.Join(args, " "), stdout.String(), stderr.String())
	}
	d.transcript.Write([]byte(stdout.String() + stderr.String()))
	return result{code: exitCode(d.t, args, err), stdout: stdout.String(), stderr: stderr.String()}
}

type keyRow struct {
	id     string
	status string
	copies int
}

var (
	keyRowPattern = regexp.MustCompile(`^([kx][0-9a-f]+): (active|superseded|retired),`)
	copiesPattern = regexp.MustCompile(`, ([0-9]+) ACTIVE cop(y|ies)\s*$`)
)

func (d *deployment) keys() []keyRow {
	d.t.Helper()
	r := d.must("encryption", "key", "list")
	var rows []keyRow
	for _, line := range strings.Split(r.stdout, "\n") {
		m := keyRowPattern.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		row := keyRow{id: m[1], status: m[2], copies: -1}
		if c := copiesPattern.FindStringSubmatch(line); c != nil {
			fmt.Sscanf(c[1], "%d", &row.copies)
		}
		rows = append(rows, row)
	}
	return rows
}

func (d *deployment) keyWith(status string) keyRow {
	d.t.Helper()
	var found []keyRow
	for _, k := range d.keys() {
		if k.status == status {
			found = append(found, k)
		}
	}
	if len(found) != 1 {
		d.t.Fatalf("want exactly one %s key, have %v", status, found)
	}
	return found[0]
}

func contains(s, sub string) bool { return strings.Contains(s, sub) }

func expect(t *testing.T, step string, r result, code int, wants ...string) {
	t.Helper()
	if r.code != code {
		t.Errorf("%s: exit %d, want %d\nstdout:\n%s\nstderr:\n%s", step, r.code, code, r.stdout, r.stderr)
	}
	for _, want := range wants {
		if !strings.Contains(r.both(), want) {
			t.Errorf("%s: output does not contain %q\nstdout:\n%s\nstderr:\n%s", step, want, r.stdout, r.stderr)
		}
	}
}

func unpauseQuietly(m *minio) error {
	_, err := docker(30*time.Second, "unpause", m.container)
	return err
}
