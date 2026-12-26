package incremental_test

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"
)

type runbook struct {
	t     *testing.T
	home  string
	docs  string
	shims map[*deployment]string
}

func newRunbook(t *testing.T, ds ...*deployment) *runbook {
	t.Helper()
	if checkout == "" {
		t.Fatal("this build has no source checkout, so the runbook it ships can't be read")
	}
	raw, err := os.ReadFile(filepath.Join(checkout, "docs", "incremental-runbooks.md"))
	if err != nil {
		t.Fatalf("reading the runbook this build ships: %v", err)
	}
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, "retnd"), 0o755); err != nil {
		t.Fatal(err)
	}
	env := fmt.Sprintf("STATE_DIR=%s\nPUID=%d\nPGID=%d\n", filepath.Dir(ds[0].state), os.Getuid(), os.Getgid())
	if err := os.WriteFile(filepath.Join(home, "retnd", ".env"), []byte(env), 0o600); err != nil {
		t.Fatal(err)
	}
	r := &runbook{t: t, home: home, docs: string(raw), shims: map[*deployment]string{}}
	for i, d := range ds {
		dir := filepath.Join(home, fmt.Sprintf("bin%d", i))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		shim := fmt.Sprintf("#!/bin/sh\ncat >/dev/null\nexec %q \"$@\" --config %q\n", d.bin, d.config)
		if err := os.WriteFile(filepath.Join(dir, "retnd"), []byte(shim), 0o755); err != nil {
			t.Fatal(err)
		}
		r.shims[d] = dir
	}
	return r
}

func (r *runbook) block(name string) string {
	r.t.Helper()
	m := regexp.MustCompile("(?s)```sh " + regexp.QuoteMeta(name) + "\n(.*?)\n```").FindStringSubmatch(r.docs)
	if m == nil {
		r.t.Fatalf("the runbook has no block named %s", name)
	}
	return m[1]
}

func (r *runbook) try(name string, d *deployment, replace map[string]string) result {
	r.t.Helper()
	script := r.block(name)
	for from, to := range replace {
		if !strings.Contains(script, from) {
			r.t.Fatalf("the block %s has no %q to replace", name, from)
		}
		script = strings.Replace(script, from, to, 1)
	}
	cmd := exec.Command("bash")
	cmd.Stdin = strings.NewReader(script)
	cmd.Dir = r.home
	cmd.Env = append(d.environ(nil), "HOME="+r.home, "PATH="+r.shims[d]+":"+os.Getenv("PATH"))
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	res := result{argv: []string{"runbook", name}, stdout: stdout.String(), stderr: stderr.String()}
	if exit, ok := err.(*exec.ExitError); ok {
		res.code = exit.ExitCode()
	} else if err != nil {
		r.t.Fatalf("running the block %s: %v", name, err)
	}
	return res
}

func (r *runbook) run(name string, d *deployment) result {
	r.t.Helper()
	res := r.try(name, d, nil)
	if res.code != 0 {
		r.t.Fatalf("the runbook's block %s failed\n%s", name, res)
	}
	return res
}

func (r *runbook) perFile(d *deployment, set, name string) result {
	r.t.Helper()
	return r.try("runbook6-perfile", d, map[string]string{
		"SOURCE=nas SET=docs NAME=report.txt SET_DIR=/srv/backups/docs": fmt.Sprintf("SOURCE=nas SET=%s NAME=%s SET_DIR=%s", set, name, d.path("backups", set)),
	})
}

type upgradedDeployment struct {
	v081, next *deployment
	root       string
	kept       string
	since      string
	snapshots  []snapshotRun
}

func configForTheRunbook(root string) string {
	set := func(id, extra string) []string {
		lines := []string{
			"      - id: " + id,
			"        engine: artifact",
			"        remote:",
			"          type: local",
			"        remote_path: " + filepath.Join(root, "sources", id),
			"        local_path: " + filepath.Join(root, "backups", id),
			"        stale_after: 48h",
		}
		if extra == "readonly" {
			lines = append(lines, "        read_only: true")
		}
		lines = append(lines, "        completion:", "          strategy: stable", "          stable_for: 1s")
		if extra != "readonly" {
			lines = append(lines, "          delete_safety_delay: 1s")
		}
		return lines
	}
	lines := []string{
		"poll_interval: 1h",
		"state:",
		"  database: " + filepath.Join(root, "state", "state.db"),
		"sources:",
		"  - id: nas",
		"    backup_sets:",
	}
	lines = append(lines, set("plain", "readonly")...)
	lines = append(lines, set("plain2", "readonly")...)
	lines = append(lines, set("movers", "")...)
	lines = append(lines, set("movers2", "")...)
	lines = append(lines,
		"      - id: docs",
		"        engine: kopia",
		"        uuid: 6f1c2a52-9d0e-4b7a-8f61-3c5d2e1a0b94",
		"        repository_domain: home",
		"        remote:",
		"          type: local",
		"        remote_path: "+filepath.Join(root, "sources", "docs"),
		"        stale_after: 48h",
		"storage_mediums:",
		"  - id: local",
		"    type: local_volume",
		"    path: "+filepath.Join(root, "backups", "plain"),
		"repository_domains:",
		"  - id: home",
		"    isolation: isolated",
		"    passphrase:",
		"      file: "+filepath.Join(root, "home.passphrase"),
		"",
	)
	return strings.Join(lines, "\n")
}

func upgradedWithFilesOfTheSameName(t *testing.T) *upgradedDeployment {
	t.Helper()
	old := build081(t)
	root := t.TempDir()
	v081 := newDeployment(t, old, root)
	next := newDeployment(t, cli, root)
	for _, s := range []string{"plain", "plain2", "movers", "movers2", "docs"} {
		if err := os.MkdirAll(v081.path("sources", s), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(t, v081.path("sources", "plain", "one.txt"), "plain one\n")
	writeFile(t, v081.path("sources", "movers", "m1.txt"), "movers one\n")
	writeFile(t, v081.path("sources", "docs", "tree.bin"), noise(7, 96<<10))
	writeFile(t, v081.config, configForTheRunbook(root))
	if err := os.WriteFile(v081.path("home.passphrase"), []byte("a passphrase the operator chose 0081"), 0o600); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1200 * time.Millisecond)
	v081.must("check")
	v081.retnd("run")
	time.Sleep(1500 * time.Millisecond)
	v081.retnd("run")

	writeFile(t, v081.path("sources", "plain", "two.txt"), "plain two\n")
	writeFile(t, v081.path("sources", "plain", "same.txt"), "plain same\n")
	writeFile(t, v081.path("sources", "plain2", "same.txt"), "plain2 same\n")
	writeFile(t, v081.path("sources", "movers", "m2.txt"), "movers m2\n")
	writeFile(t, v081.path("sources", "movers2", "m2.txt"), "movers2 m2\n")
	time.Sleep(1200 * time.Millisecond)
	next.must("check")
	next.must("artifacts")
	next.daemonFor(4 * time.Second)
	next.retnd("run")
	time.Sleep(1500 * time.Millisecond)
	next.retnd("run")

	for _, s := range []string{"movers", "movers2"} {
		if entries, _ := os.ReadDir(v081.path("sources", s)); len(entries) != 0 {
			t.Fatalf("the set %s should have removed its source, and still holds %d entries", s, len(entries))
		}
	}
	u := &upgradedDeployment{v081: v081, next: next, root: root}
	u.kept = preMigrationCopy(t, filepath.Dir(next.state))
	u.since = copyTime(t, u.kept)
	listed := next.must("artifacts", "--since", u.since).stdout
	for _, id := range []string{"nas/plain/two.txt", "nas/plain/same.txt", "nas/plain2/same.txt", "nas/movers/m2.txt", "nas/movers2/m2.txt"} {
		if !strings.Contains(listed, id) {
			t.Fatalf("artifacts --since %s should list %s\n%s", u.since, id, listed)
		}
	}
	if strings.Contains(listed, "one.txt") || strings.Contains(listed, "m1.txt") {
		t.Fatalf("artifacts --since %s lists files from before the upgrade\n%s", u.since, listed)
	}
	u.snapshots = succeeded(next.snapshots("nas/docs"))
	if len(u.snapshots) == 0 {
		t.Fatal("the incremental set took no snapshot after the upgrade")
	}
	return u
}

func contentOf(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func digest(t *testing.T, path string) [32]byte {
	t.Helper()
	return sha256.Sum256([]byte(contentOf(t, path)))
}

func (u *upgradedDeployment) allRetained(t *testing.T, who string, d *deployment) {
	t.Helper()
	states := artifactStates(t, d)
	noFailed(t, who, states)
	if len(states) != 7 {
		t.Errorf("%s: %d artifacts, want 7: %v", who, len(states), states)
	}
	for _, id := range []string{"nas/plain/two.txt", "nas/plain/same.txt", "nas/plain2/same.txt"} {
		if states[id] != "REMOTE_RETAINED" {
			t.Errorf("%s: %s is %q, want REMOTE_RETAINED", who, id, states[id])
		}
	}
	for _, id := range []string{"nas/movers/m2.txt", "nas/movers2/m2.txt"} {
		if states[id] != "COMPLETE" {
			t.Errorf("%s: %s is %q, want COMPLETE", who, id, states[id])
		}
	}
	want := map[string]string{
		"plain/two.txt": "plain two\n", "plain/same.txt": "plain same\n", "plain2/same.txt": "plain2 same\n",
		"movers/m2.txt": "movers m2\n", "movers2/m2.txt": "movers2 m2\n",
	}
	for rel, body := range want {
		if got := contentOf(t, filepath.Join(u.root, "backups", rel)); got != body {
			t.Errorf("%s: backups/%s holds %q, want %q", who, rel, got, body)
		}
	}
}

func TestTheRunbookRollbackAsWrittenKeepsEveryFile_1707(t *testing.T) {
	u := upgradedWithFilesOfTheSameName(t)
	rb := newRunbook(t, u.v081, u.next)

	rb.run("runbook6-swap", u.v081)
	fi, err := os.Stat(u.v081.state)
	if err != nil {
		t.Fatal(err)
	}
	if st := fi.Sys().(*syscall.Stat_t); int(st.Uid) != os.Getuid() || fi.Mode().Perm()&0o077 != 0 {
		t.Errorf("state.db is owned by %d with mode %v, want %d and no access for others", st.Uid, fi.Mode().Perm(), os.Getuid())
	}
	if _, err := os.Stat(u.v081.state + ".after-upgrade"); err != nil {
		t.Fatalf("the migrated journal was not kept: %v", err)
	}
	u.v081.must("check")

	dry := rb.run("runbook6-rebuild", u.v081)
	if !strings.Contains(dry.stdout, "would reconstruct 5 artifact(s)") || !strings.Contains(dry.stdout, "catalog rebuild complete: reconstructed 5 artifact(s)") {
		t.Errorf("the rebuild should find the five files backed up since the upgrade\n%s", dry)
	}
	again := rb.run("runbook6-rebuild", u.v081)
	if !strings.Contains(again.stdout, "catalog rebuild complete: reconstructed 0 artifact(s)") {
		t.Errorf("the rebuild run a second time should add nothing\n%s", again)
	}

	u.v081.retnd("run")
	time.Sleep(1500 * time.Millisecond)
	u.v081.retnd("run")
	u.allRetained(t, "0.8.1 after the runbook's steps", u.v081)
	status := u.v081.retnd("status").stdout
	for _, set := range []string{"plain", "plain2", "movers", "movers2"} {
		if !strings.Contains(status, "nas/"+set+": HEALTHY") {
			t.Errorf("nas/%s is not HEALTHY under 0.8.1\n%s", set, status)
		}
	}
	for _, id := range []string{"nas/plain/same.txt", "nas/plain2/same.txt", "nas/movers/m2.txt", "nas/movers2/m2.txt"} {
		if v := u.v081.must("validate", id); !strings.Contains(v.both(), "passed=true") {
			t.Errorf("validate %s under 0.8.1\n%s", id, v)
		}
	}
	to := u.v081.path("restored-by-081")
	restore := u.v081.retndEnv(map[string]string{"RETND_INCREMENTAL_ENGINE": "1"}, "snapshot", "restore", "nas/docs", "--snapshot", u.snapshots[0].SnapshotID, "--to", to)
	if restore.code != 0 {
		t.Fatalf("0.8.1 could not restore a snapshot this build wrote\n%s", restore)
	}
	sameTree(t, "a snapshot this build took, restored by 0.8.1", u.v081.path("sources", "docs"), to)

	u.next.daemonFor(4 * time.Second)
	u.next.must("check")
	u.allRetained(t, "this build started again", u.next)
	listed := u.next.snapshots("nas/docs")
	for _, s := range u.snapshots {
		found := false
		for _, l := range listed {
			found = found || l.SnapshotID == s.SnapshotID
		}
		if !found {
			t.Errorf("going forward again, this build does not list snapshot %s", s.SnapshotID)
		}
	}
}

func TestEveryStepOfTheRunbookRollbackCanBeStoppedAndRunAgain_1707(t *testing.T) {
	u := upgradedWithFilesOfTheSameName(t)
	rb := newRunbook(t, u.v081, u.next)
	stateDir := filepath.Dir(u.v081.state)
	saved := t.TempDir()
	copyTree(t, stateDir, saved)
	migrated := digest(t, u.v081.state)
	original := digest(t, filepath.Join(u.kept, "state.db"))

	reset := func() {
		if err := os.RemoveAll(stateDir); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(stateDir, 0o755); err != nil {
			t.Fatal(err)
		}
		copyTree(t, saved, stateDir)
	}
	copyIn := func() {
		raw := contentOf(t, filepath.Join(u.kept, "state.db"))
		if err := os.WriteFile(u.v081.state+".rollback-new", []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	moveAside := func() {
		for _, s := range []string{"-wal"} {
			if _, err := os.Stat(u.v081.state + s); err == nil {
				if err := os.Rename(u.v081.state+s, u.v081.state+".after-upgrade"+s); err != nil {
					t.Fatal(err)
				}
			}
		}
		_ = os.Remove(u.v081.state + "-shm")
		if err := os.Rename(u.v081.state, u.v081.state+".after-upgrade"); err != nil {
			t.Fatal(err)
		}
	}

	stops := []struct {
		name  string
		setup func()
	}{
		{"nothing done yet", func() {}},
		{"stopped after the old journal was copied in", copyIn},
		{"stopped after the migrated journal was moved aside", func() { copyIn(); moveAside() }},
	}
	for _, stop := range stops {
		t.Run(stop.name, func(t *testing.T) {
			reset()
			stop.setup()
			rb.run("runbook6-swap", u.v081)
			if got := digest(t, u.v081.state); got != original {
				t.Errorf("state.db is not the journal from before the upgrade")
			}
			if got := digest(t, u.v081.state+".after-upgrade"); got != migrated {
				t.Errorf("state.db.after-upgrade is not the migrated journal")
			}
			if _, err := os.Stat(u.v081.state + ".rollback-new"); err == nil {
				t.Errorf("state.db.rollback-new was left behind")
			}
			u.v081.must("check")
		})
	}

	t.Run("a swap that already finished refuses to run again and changes nothing", func(t *testing.T) {
		reset()
		rb.run("runbook6-swap", u.v081)
		before := digest(t, u.v081.state+".after-upgrade")
		second := rb.try("runbook6-swap", u.v081, nil)
		if second.code == 0 || !strings.Contains(second.both(), "already exists") {
			t.Fatalf("a second swap should refuse\n%s", second)
		}
		if digest(t, u.v081.state+".after-upgrade") != before || digest(t, u.v081.state) != original {
			t.Errorf("the refused swap changed a journal")
		}
	})

	t.Run("a start of 0.8.1 between the swap and the rebuild, then the swap again", func(t *testing.T) {
		reset()
		rb.run("runbook6-swap", u.v081)
		u.v081.must("check")
		u.v081.retnd("run")
		again := rb.try("runbook6-swap", u.v081, nil)
		if again.code == 0 {
			t.Fatalf("the swap ran over a rollback that was already done\n%s", again)
		}
		if digest(t, u.v081.state+".after-upgrade") != migrated {
			t.Errorf("the migrated journal was lost")
		}
	})

	t.Run("this build started between the swap and the rebuild, then the swap again", func(t *testing.T) {
		reset()
		rb.run("runbook6-swap", u.v081)
		u.next.daemonFor(4 * time.Second)
		u.next.retnd("run")
		again := rb.try("runbook6-swap", u.v081, nil)
		if again.code == 0 {
			t.Fatalf("the swap ran over a rollback that was already done\n%s", again)
		}
		if digest(t, u.v081.state+".after-upgrade") != migrated {
			t.Errorf("the migrated journal was lost")
		}
		states := artifactStates(t, u.next)
		if states["nas/plain/two.txt"] != "FAILED" {
			t.Errorf("this build, started before the rebuild, should find the file without a row and fail it like 0.8.1 does: %v", states)
		}
		for _, f := range [][2]string{{"plain", "two.txt"}, {"plain", "same.txt"}, {"plain2", "same.txt"}} {
			rb.perFile(u.next, f[0], f[1])
			if again := rb.perFile(u.next, f[0], f[1]); again.code == 0 || !strings.Contains(again.both(), "is already there") {
				t.Errorf("the per-file step run a second time should say the name is already in rollback-aside and stop\n%s", again)
			}
		}
		noFailed(t, "this build after the per-file step", artifactStates(t, u.next))
		rb.run("runbook6-rebuild", u.next)
		u.next.retnd("run")
		time.Sleep(1500 * time.Millisecond)
		u.next.retnd("run")
		u.allRetained(t, "this build after the per-file step and the rebuild", u.next)
	})

	t.Run("a build started after the migrated journal was moved aside, then the swap and the rebuild", func(t *testing.T) {
		reset()
		copyIn()
		moveAside()
		u.v081.retnd("run")
		if _, err := os.Stat(u.v081.state); err != nil {
			t.Fatalf("no build made a state.db of its own, so this case did not reach the half-done swap: %v", err)
		}
		refused := rb.try("runbook6-swap", u.v081, nil)
		if refused.code == 0 || !strings.Contains(refused.both(), "halfway through this swap") {
			t.Fatalf("the swap should say a build was started halfway through it\n%s", refused)
		}
		if digest(t, u.v081.state+".after-upgrade") != migrated {
			t.Fatalf("the migrated journal was lost")
		}
		for _, suffix := range []string{"", "-wal", "-shm"} {
			if _, err := os.Stat(u.v081.state + suffix); err == nil {
				if err := os.Rename(u.v081.state+suffix, u.v081.state+".made-by-a-start"+suffix); err != nil {
					t.Fatal(err)
				}
			}
		}
		rb.run("runbook6-swap", u.v081)
		if digest(t, u.v081.state) != original {
			t.Errorf("state.db is not the journal from before the upgrade")
		}
		rb.run("runbook6-rebuild", u.v081)
		u.v081.retnd("run")
		time.Sleep(1500 * time.Millisecond)
		u.v081.retnd("run")
		u.allRetained(t, "0.8.1 after the half-done swap, the swap and the rebuild", u.v081)
	})
}

func TestARunbookRollbackAfterAFirstCycleNeedsThePerFileStep_1707(t *testing.T) {
	u := upgradedWithFilesOfTheSameName(t)
	rb := newRunbook(t, u.v081, u.next)
	rb.run("runbook6-swap", u.v081)
	u.v081.must("check")
	u.v081.retnd("run")
	states := artifactStates(t, u.v081)
	for _, id := range []string{"nas/plain/two.txt", "nas/plain/same.txt", "nas/plain2/same.txt"} {
		if states[id] != "FAILED" {
			t.Errorf("%s should be FAILED when 0.8.1 runs before the rebuild: %v", id, states)
		}
	}

	rebuilt := rb.try("runbook6-rebuild", u.v081, nil)
	if !strings.Contains(rebuilt.stdout, "catalog rebuild complete: reconstructed 2 artifact(s)") {
		t.Errorf("the rebuild should give back the two files whose source is gone, and only those\n%s", rebuilt)
	}
	if rebuilt.code == 0 || strings.Count(rebuilt.stderr, "disagrees with it; nothing was changed") < 3 {
		t.Errorf("the rebuild should exit 1 and name the three FAILED files it can't fix\n%s", rebuilt)
	}

	for _, f := range [][2]string{{"plain", "two.txt"}, {"plain", "same.txt"}, {"plain2", "same.txt"}} {
		rb.perFile(u.v081, f[0], f[1])
		if again := rb.perFile(u.v081, f[0], f[1]); again.code == 0 || !strings.Contains(again.both(), "is already there") {
			t.Errorf("the per-file step run a second time should say the name is already in rollback-aside and stop\n%s", again)
		}
	}
	u.v081.retnd("run")
	u.allRetained(t, "0.8.1 after the per-file step", u.v081)
	asides := map[string]string{
		"plain/same.txt": "plain same\n", "plain2/same.txt": "plain2 same\n", "plain/two.txt": "plain two\n",
	}
	for rel, body := range asides {
		if got := contentOf(t, filepath.Join(u.root, "state", "rollback-aside", "nas", rel)); got != body {
			t.Errorf("rollback-aside/nas/%s holds %q, want %q", rel, got, body)
		}
	}
}

func TestTheForwardBlockCanBeStoppedAtEveryLineAndRunAgain_1707(t *testing.T) {
	u := upgradedWithFilesOfTheSameName(t)
	rb := newRunbook(t, u.v081, u.next)
	stateDir := filepath.Dir(u.v081.state)
	migrated := digest(t, u.v081.state)
	original := digest(t, filepath.Join(u.kept, "state.db"))
	rb.run("runbook6-swap", u.v081)
	u.v081.must("check")
	saved := t.TempDir()
	copyTree(t, stateDir, saved)

	reset := func() {
		if err := os.RemoveAll(stateDir); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(stateDir, 0o755); err != nil {
			t.Fatal(err)
		}
		copyTree(t, saved, stateDir)
	}
	rename := func(from, to string) {
		if err := os.Rename(filepath.Join(stateDir, from), filepath.Join(stateDir, to)); err != nil {
			t.Fatal(err)
		}
	}
	touch := func(name string) {
		if err := os.WriteFile(filepath.Join(stateDir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	gone := func(name string) bool {
		_, err := os.Stat(filepath.Join(stateDir, name))
		return err != nil
	}

	stops := []struct {
		name  string
		setup func()
	}{
		{"nothing done yet", func() {}},
		{"stopped after the log of the 0.8.1 journal was moved aside", func() {
			touch("state.db-wal")
			touch("state.db-shm")
			rename("state.db-wal", "state.db.rolled-back-wal")
			if err := os.Remove(filepath.Join(stateDir, "state.db-shm")); err != nil {
				t.Fatal(err)
			}
		}},
		{"stopped after the 0.8.1 journal was moved aside", func() { rename("state.db", "state.db.rolled-back") }},
		{"stopped after the migrated journal was put back and before its log", func() {
			rename("state.db", "state.db.rolled-back")
			rename("state.db.after-upgrade", "state.db")
			touch("state.db.after-upgrade-wal")
		}},
	}
	for _, stop := range stops {
		t.Run(stop.name, func(t *testing.T) {
			reset()
			stop.setup()
			pendingLog := !gone("state.db.after-upgrade-wal")
			res := rb.try("runbook6-forward", u.v081, nil)
			if res.code != 0 {
				t.Fatalf("running the forward block again after a stop failed\n%s", res)
			}
			if got := digest(t, u.v081.state); got != migrated {
				t.Errorf("state.db is not the migrated journal")
			}
			if !gone("state.db.after-upgrade") {
				t.Errorf("state.db.after-upgrade is still there")
			}
			if pendingLog && (gone("state.db-wal") || !gone("state.db.after-upgrade-wal")) {
				t.Errorf("the log of the migrated journal was not put back")
			}
			if got := digest(t, filepath.Join(stateDir, "state.db.rolled-back")); got != original {
				t.Errorf("state.db.rolled-back is not the journal from before the upgrade")
			}
		})
	}

	t.Run("a build started halfway made its own journal, and the block refuses and changes nothing", func(t *testing.T) {
		reset()
		rename("state.db", "state.db.rolled-back")
		touch("state.db")
		res := rb.try("runbook6-forward", u.v081, nil)
		if res.code == 0 || !strings.Contains(res.stderr, "Nothing was changed") {
			t.Fatalf("the block should refuse and say nothing was changed\n%s", res)
		}
		if gone("state.db.after-upgrade") || gone("state.db.rolled-back") {
			t.Errorf("the block moved something")
		}
	})

	t.Run("a build started after the migrated journal was put back and before its log made its own log, and the block refuses and changes nothing", func(t *testing.T) {
		reset()
		rename("state.db", "state.db.rolled-back")
		rename("state.db.after-upgrade", "state.db")
		touch("state.db.after-upgrade-wal")
		touch("state.db-wal")
		res := rb.try("runbook6-forward", u.v081, nil)
		if res.code == 0 || !strings.Contains(res.stderr, "Nothing was changed") {
			t.Fatalf("the block should refuse and say nothing was changed\n%s", res)
		}
		if gone("state.db.after-upgrade-wal") {
			t.Errorf("the block moved the log of the migrated journal")
		}
	})

	t.Run("a build started after the 0.8.1 log was moved aside made another log, and the block refuses and changes nothing", func(t *testing.T) {
		reset()
		touch("state.db-wal")
		rename("state.db-wal", "state.db.rolled-back-wal")
		touch("state.db-wal")
		res := rb.try("runbook6-forward", u.v081, nil)
		if res.code == 0 || !strings.Contains(res.stderr, "Nothing was changed") {
			t.Fatalf("the block should refuse and say nothing was changed\n%s", res)
		}
		if gone("state.db.after-upgrade") {
			t.Errorf("the block moved the migrated journal")
		}
	})

	t.Run("the journal the install guide moved aside, with its log, goes back with the log", func(t *testing.T) {
		reset()
		rename("state.db.after-upgrade", "state.db.superseded")
		touch("state.db-wal.superseded")
		rb.run("runbook6-forward", u.v081)
		if got := digest(t, u.v081.state); got != migrated {
			t.Errorf("state.db is not the migrated journal")
		}
		if gone("state.db-wal") || !gone("state.db-wal.superseded") || !gone("state.db.after-upgrade-wal") {
			t.Errorf("the log of the migrated journal did not end up as state.db-wal")
		}
	})

	t.Run("a forward that already finished says so and changes nothing", func(t *testing.T) {
		reset()
		rb.run("runbook6-forward", u.v081)
		res := rb.try("runbook6-forward", u.v081, nil)
		if res.code != 0 || !strings.Contains(res.stdout, "already the migrated journal") {
			t.Fatalf("the second run should say state.db is already the migrated journal\n%s", res)
		}
		if got := digest(t, u.v081.state); got != migrated {
			t.Errorf("state.db changed")
		}
	})
}

func (d *deployment) daemonKilled(wait time.Duration) {
	d.t.Helper()
	cmd := exec.Command(d.bin, "daemon", "--config", d.config)
	cmd.Dir = d.root
	cmd.Env = d.environ(nil)
	if err := cmd.Start(); err != nil {
		d.t.Fatal(err)
	}
	time.Sleep(wait)
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
}

func TestARollbackAfterAKilledDaemonRefusesUntilItsLogIsFoldedInAndLosesNothing_1707(t *testing.T) {
	u := upgradedWithFilesOfTheSameName(t)
	rb := newRunbook(t, u.v081, u.next)
	writeFile(t, u.v081.path("sources", "plain", "wal.txt"), "written while the daemon was running\n")
	time.Sleep(1200 * time.Millisecond)
	u.next.retnd("run")
	time.Sleep(1500 * time.Millisecond)
	u.next.daemonKilled(6 * time.Second)
	log, err := os.Stat(u.v081.state + "-wal")
	if err != nil || log.Size() == 0 {
		t.Fatalf("the killed daemon left no log in the state directory, so this case proves nothing: %v", err)
	}
	before := digest(t, u.v081.state)

	res := rb.try("runbook6-swap", u.v081, nil)
	if res.code == 0 || !strings.Contains(res.stderr, "state.db-wal is still here") || !strings.Contains(res.stderr, "Nothing was changed") {
		t.Fatalf("the swap should refuse while the log is there, and say nothing was changed\n%s", res)
	}
	if _, err := os.Stat(u.v081.state + ".after-upgrade"); err == nil {
		t.Errorf("the refused swap moved the migrated journal")
	}
	if got := digest(t, u.v081.state); got != before {
		t.Errorf("the refused swap changed state.db")
	}

	listed := u.next.must("artifacts", "--since", u.since).stdout
	if !strings.Contains(listed, "nas/plain/wal.txt") {
		t.Fatalf("the list from step 1 should show the file the daemon backed up\n%s", listed)
	}
	if _, err := os.Stat(u.v081.state + "-wal"); err == nil {
		t.Fatalf("a command of the new build did not fold the log in, so the runbook's step 1 would not either")
	}

	rb.run("runbook6-swap", u.v081)
	u.v081.must("check")
	rb.run("runbook6-rebuild", u.v081)
	u.v081.retnd("run")
	if got := artifactStates(t, u.v081)["nas/plain/wal.txt"]; got != "REMOTE_RETAINED" {
		t.Errorf("nas/plain/wal.txt is %q under 0.8.1 after the rollback, want REMOTE_RETAINED", got)
	}

	rb.run("runbook6-forward", u.v081)
	rb.run("runbook6-rebuild", u.next)
	if got := artifactStates(t, u.next)["nas/plain/wal.txt"]; got != "REMOTE_RETAINED" {
		t.Errorf("nas/plain/wal.txt is %q after going forward, want REMOTE_RETAINED", got)
	}
	states := artifactStates(t, u.next)
	if len(states) != 8 {
		t.Errorf("after going forward from a killed daemon there are %d artifacts, want 8: %v", len(states), states)
	}
	for id, state := range states {
		if state == "FAILED" {
			t.Errorf("%s is FAILED after going forward from a killed daemon: %v", id, states)
		}
	}
}

func TestTheForwardBlockTakesTheJournalTheInstallGuideMovedAside_1707(t *testing.T) {
	u := upgradedWithFilesOfTheSameName(t)
	rb := newRunbook(t, u.v081, u.next)
	stateDir := filepath.Dir(u.v081.state)
	migrated := digest(t, u.v081.state)
	if err := os.Rename(u.v081.state, u.v081.state+".superseded"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(u.v081.state, []byte(contentOf(t, filepath.Join(u.kept, "state.db"))), 0o600); err != nil {
		t.Fatal(err)
	}
	u.v081.must("check")
	rb.run("runbook6-rebuild", u.v081)
	u.v081.retnd("run")

	res := rb.run("runbook6-forward", u.v081)
	if !strings.Contains(res.stdout, "migrated journal again") {
		t.Errorf("the forward block should say the migrated journal is back\n%s", res)
	}
	if got := digest(t, u.v081.state); got != migrated {
		t.Errorf("state.db is not the migrated journal after going forward from the install guide's route")
	}
	if _, err := os.Stat(filepath.Join(stateDir, "state.db.rolled-back")); err != nil {
		t.Errorf("the 0.8.1 journal was not kept as state.db.rolled-back")
	}
	rb.run("runbook6-rebuild", u.next)
	u.allRetained(t, "after going forward from the install guide's route", u.next)
}
