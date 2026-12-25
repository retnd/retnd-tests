package incremental_test

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/retnd/retnd-tests/tools/getbuild"
)

const release081 = "a2b0ee26ccf69c8a0f28a410339fbffe4e9cc4ed"

const gateDisabledSentence081 = "the incremental (kopia) backup engine is disabled in this deployment"

const schemaNewerSentence081 = "database schema is newer than this binary's migrations"

const schemaOf081 = "23"

func build081(t *testing.T) string {
	t.Helper()
	t.Setenv("RETND_MODE", "source")
	build, err := getbuild.Resolve(repoRoot, getbuild.Pin{Mode: "source", Commit: release081, Version: "0.8.1", SourceBuilder: "go"})
	if err != nil {
		t.Fatalf("building the 0.8.1 release (%s) to roll back to: %v", release081, err)
	}
	if _, err := getbuild.Handshake(build); err != nil {
		t.Fatalf("the 0.8.1 build does not say it is %s: %v", release081, err)
	}
	return build.CLI
}

func configWritten081(root string) string {
	return strings.Join([]string{
		"poll_interval: 1h",
		"state:",
		"  database: " + filepath.Join(root, "state", "state.db"),
		"sources:",
		"  - id: nas",
		"    backup_sets:",
		"      - id: plain",
		"        engine: artifact",
		"        remote:",
		"          type: local",
		"        remote_path: " + filepath.Join(root, "sources", "plain"),
		"        local_path: " + filepath.Join(root, "backups", "plain"),
		"        stale_after: 48h",
		"        read_only: true",
		"        completion:",
		"          strategy: stable",
		"          stable_for: 1s",
		"      - id: docs",
		"        engine: kopia",
		"        uuid: 6f1c2a52-9d0e-4b7a-8f61-3c5d2e1a0b94",
		"        repository_domain: home",
		"        remote:",
		"          type: local",
		"        remote_path: " + filepath.Join(root, "sources", "docs"),
		"        stale_after: 48h",
		"storage_mediums:",
		"  - id: local",
		"    type: local_volume",
		"    path: " + filepath.Join(root, "backups", "plain"),
		"repository_domains:",
		"  - id: home",
		"    isolation: isolated",
		"    passphrase:",
		"      file: " + filepath.Join(root, "home.passphrase"),
		"",
	}, "\n")
}

func preMigrationCopy(t *testing.T, stateDir string) string {
	t.Helper()
	found, err := filepath.Glob(filepath.Join(stateDir, "pre-migration-*-schema"+schemaOf081))
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(found)
	if len(found) == 0 {
		t.Fatalf("the upgrade left no pre-migration copy of schema %s beside the journal in %s, so a build that refuses the migrated journal has no way back", schemaOf081, stateDir)
	}
	copyDir := found[len(found)-1]
	for _, name := range []string{"MANIFEST", "state.db"} {
		if _, err := os.Stat(filepath.Join(copyDir, name)); err != nil {
			t.Fatalf("the pre-migration copy %s has no %s: %v", copyDir, name, err)
		}
	}
	return copyDir
}

func putTheJournalCopyBack(t *testing.T, copyDir, journal string) {
	t.Helper()
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if err := os.Remove(journal + suffix); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
	for _, suffix := range []string{"", "-wal"} {
		raw, err := os.ReadFile(filepath.Join(copyDir, "state.db"+suffix))
		if os.IsNotExist(err) && suffix != "" {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(journal+suffix, raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func artifactStates(t *testing.T, d *deployment) map[string]string {
	t.Helper()
	states := map[string]string{}
	for _, line := range strings.Split(d.must("artifacts").stdout, "\n") {
		fields := strings.Fields(line)
		if len(fields) > 1 && strings.Count(fields[0], "/") >= 2 {
			states[fields[0]] = fields[1]
		}
	}
	return states
}

func copyTime(t *testing.T, copyDir string) string {
	t.Helper()
	m := regexp.MustCompile(`^pre-migration-(\d{8}T\d{6}Z)-schema`).FindStringSubmatch(filepath.Base(copyDir))
	if m == nil {
		t.Fatalf("%s is not named for the time it was taken", copyDir)
	}
	at, err := time.Parse("20060102T150405Z", m[1])
	if err != nil {
		t.Fatal(err)
	}
	return at.Format(time.RFC3339)
}

func keepTheJournalAside(t *testing.T, journal string) string {
	t.Helper()
	aside := journal + ".after-upgrade"
	for _, suffix := range []string{"", "-wal"} {
		raw, err := os.ReadFile(journal + suffix)
		if os.IsNotExist(err) && suffix != "" {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(aside+suffix, raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return aside
}

func putTheJournalAsideBack(t *testing.T, aside, journal string) {
	t.Helper()
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if err := os.Remove(journal + suffix); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
	for _, suffix := range []string{"", "-wal"} {
		raw, err := os.ReadFile(aside + suffix)
		if os.IsNotExist(err) && suffix != "" {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(journal+suffix, raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func moveOutOfTheSet(t *testing.T, setDir, safe, name string) {
	t.Helper()
	if err := os.MkdirAll(safe, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{name, name + ".manifest.json"} {
		if err := os.Rename(filepath.Join(setDir, n), filepath.Join(safe, n)); err != nil {
			t.Fatal(err)
		}
	}
}

func clearTheCollision(t *testing.T, d *deployment, setDir, safe, name, id string) {
	t.Helper()
	moveOutOfTheSet(t, setDir, safe, name)
	d.must("retry", id)
	d.retnd("run")
}

func noFailed(t *testing.T, who string, states map[string]string) {
	t.Helper()
	for id, state := range states {
		if state == "FAILED" {
			t.Errorf("%s: %s is FAILED", who, id)
		}
	}
}

func TestUpgradingFrom081AndRollingBackLosesNothing_1707(t *testing.T) {
	old := build081(t)
	root := t.TempDir()
	v081 := newDeployment(t, old, root)
	next := newDeployment(t, cli, root)
	plain := v081.path("sources", "plain")
	docs := v081.path("sources", "docs")
	writeFile(t, filepath.Join(plain, "one.txt"), "retained by 0.8.1\n")
	writeFile(t, filepath.Join(docs, "tree.bin"), noise(7, 96<<10))
	writeFile(t, v081.config, configWritten081(root))
	if err := os.WriteFile(v081.path("home.passphrase"), []byte("a passphrase the operator chose 0081"), 0o600); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1200 * time.Millisecond)

	if !t.Run("0.8.1 runs the artifact set and refuses the incremental one", func(t *testing.T) {
		v081.must("check")
		run := v081.retnd("run")
		if !strings.Contains(run.both(), gateDisabledSentence081) {
			t.Fatalf("0.8.1 with no incremental_engine block should refuse the kopia set with its gate sentence\n%s", run)
		}
		if names := v081.artifactNames(); len(names) != 1 {
			t.Fatalf("0.8.1 did not retain the artifact set's file: %v", names)
		}
	}) {
		return
	}

	written, err := os.ReadFile(v081.config)
	if err != nil {
		t.Fatal(err)
	}

	var upgraded []snapshotRun
	var kept string
	if !t.Run("this build starts on the 0.8.1 state directory and config", func(t *testing.T) {
		writeFile(t, filepath.Join(plain, "two.txt"), "retained after the upgrade\n")
		time.Sleep(1200 * time.Millisecond)
		next.must("check")
		next.must("artifacts")
		next.daemonFor(4 * time.Second)
		next.must("run")
		upgraded = succeeded(next.snapshots("nas/docs"))
		if len(upgraded) == 0 {
			t.Fatalf("the incremental set declared under 0.8.1 took no snapshot once the gate resolved on")
		}
		if names := next.artifactNames(); len(names) != 2 {
			t.Fatalf("after the upgrade the artifact set holds %v, want both files", names)
		}
		kept = preMigrationCopy(t, filepath.Dir(next.state))
		sinceTheUpgrade := next.must("artifacts", "--since", copyTime(t, kept)).stdout
		if !strings.Contains(sinceTheUpgrade, "nas/plain/two.txt") || strings.Contains(sinceTheUpgrade, "nas/plain/one.txt") {
			t.Fatalf("artifacts --since the time of the journal copy should list exactly what was backed up since the upgrade\n%s", sinceTheUpgrade)
		}
	}) {
		return
	}

	t.Run("this build leaves the configuration 0.8.1 wrote byte for byte", func(t *testing.T) {
		now, err := os.ReadFile(next.config)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(now, written) {
			t.Errorf("starting and running this build rewrote the configuration 0.8.1 wrote, so the way back is no longer the file it left:\n--- before\n%s\n--- after\n%s", written, now)
		}
	})

	t.Run("0.8.1 starts again on what this build left", func(t *testing.T) {
		writeFile(t, filepath.Join(plain, "three.txt"), "retained after the rollback\n")
		time.Sleep(1200 * time.Millisecond)
		first := v081.retnd("check")
		if first.code != 0 {
			if !strings.Contains(first.both(), schemaNewerSentence081) {
				t.Fatalf("0.8.1 refuses what this build left for a reason other than the journal's schema, so the way back is not the one the CHANGELOG names\n%s", first)
			}
			putTheJournalCopyBack(t, kept, v081.state)
		}
		v081.must("check")
		run := v081.retnd("run")
		if !strings.Contains(run.both(), gateDisabledSentence081) {
			t.Errorf("after the rollback 0.8.1 should refuse the incremental set with its one sentence\n%s", run)
		}
		states := artifactStates(t, v081)
		if len(states) != 3 {
			t.Fatalf("after the rollback the artifact set holds %v, want all three files", states)
		}
		if states["nas/plain/one.txt"] != "REMOTE_RETAINED" || states["nas/plain/three.txt"] != "REMOTE_RETAINED" {
			t.Errorf("the file 0.8.1 kept before the upgrade, and the one it kept after the rollback, should both be retained: %v", states)
		}
		if states["nas/plain/two.txt"] != "FAILED" {
			t.Errorf("a file backed up after the upgrade should be the one cost of going back, FAILED under 0.8.1: %v", states)
		}
		clearTheCollision(t, v081, v081.path("backups", "plain"), v081.path("rollback-aside"), "two.txt", "nas/plain/two.txt")
		states = artifactStates(t, v081)
		noFailed(t, "0.8.1 after the runbook's step for files backed up since the upgrade", states)
		if states["nas/plain/two.txt"] != "REMOTE_RETAINED" {
			t.Errorf("two.txt after the runbook's step: %v", states)
		}
		if got, err := os.ReadFile(filepath.Join(v081.path("backups", "plain"), "two.txt")); err != nil || string(got) != "retained after the upgrade\n" {
			t.Errorf("two.txt after the runbook's step: %q %v", got, err)
		}
		enabled := map[string]string{"RETND_INCREMENTAL_ENGINE": "1"}
		to := v081.path("restored-by-081")
		restore := v081.retndEnv(enabled, "snapshot", "restore", "nas/docs", "--snapshot", upgraded[0].SnapshotID, "--to", to)
		if restore.code != 0 {
			t.Fatalf("0.8.1 could not restore a snapshot this build wrote\n%s", restore)
		}
		sameTree(t, "a snapshot this build took, restored by 0.8.1", docs, to)
	})

	t.Run("this build started again finds the snapshots the journal copy did not know", func(t *testing.T) {
		next.daemonFor(4 * time.Second)
		next.must("check")
		listed := next.snapshots("nas/docs")
		for _, s := range upgraded {
			found := false
			for _, l := range listed {
				found = found || l.SnapshotID == s.SnapshotID
			}
			if !found {
				t.Errorf("after the rollback and back, this build does not list snapshot %s it took before", s.SnapshotID)
			}
		}
		states := artifactStates(t, next)
		if len(states) != 3 {
			t.Errorf("after the rollback and back the artifact set holds %v, want all three files", states)
		}
		noFailed(t, "this build after the rollback and back", states)
	})
}

func TestARolledBackFileWhoseSourceIsGoneIsKeptAndComesBack_1707(t *testing.T) {
	old := build081(t)
	root := t.TempDir()
	v081 := newDeployment(t, old, root)
	next := newDeployment(t, cli, root)
	plain := v081.path("sources", "plain")
	setDir := v081.path("backups", "plain")
	safe := v081.path("rollback-kept")
	writeFile(t, filepath.Join(plain, "one.txt"), "retained by 0.8.1\n")
	writeFile(t, filepath.Join(v081.path("sources", "docs"), "tree.bin"), noise(7, 96<<10))
	writeFile(t, v081.config, configWritten081(root))
	if err := os.WriteFile(v081.path("home.passphrase"), []byte("a passphrase the operator chose 0081"), 0o600); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1200 * time.Millisecond)
	v081.must("check")
	v081.retnd("run")

	writeFile(t, filepath.Join(plain, "two.txt"), "the only copy is retnd's\n")
	time.Sleep(1200 * time.Millisecond)
	next.must("check")
	next.must("artifacts")
	next.daemonFor(4 * time.Second)
	next.must("run")
	kept := preMigrationCopy(t, filepath.Dir(next.state))
	afterUpgrade := keepTheJournalAside(t, next.state)
	if err := os.Remove(filepath.Join(plain, "two.txt")); err != nil {
		t.Fatal(err)
	}

	putTheJournalCopyBack(t, kept, v081.state)
	v081.must("check")
	v081.retnd("run")
	states := artifactStates(t, v081)
	noFailed(t, "0.8.1 with the source already deleted", states)
	if _, ok := states["nas/plain/two.txt"]; ok {
		t.Errorf("0.8.1 knows a file it was never told about: %v", states)
	}
	moveOutOfTheSet(t, setDir, safe, "two.txt")
	if got, err := os.ReadFile(filepath.Join(safe, "two.txt")); err != nil || string(got) != "the only copy is retnd's\n" {
		t.Fatalf("the copy moved out of the set is not intact: %q %v", got, err)
	}
	writeFile(t, filepath.Join(plain, "three.txt"), "arrived under 0.8.1\n")
	time.Sleep(1200 * time.Millisecond)
	v081.retnd("run")
	if got := artifactStates(t, v081)["nas/plain/three.txt"]; got != "REMOTE_RETAINED" {
		t.Fatalf("0.8.1 did not retain a file that arrived after the rollback: %q", got)
	}

	putTheJournalAsideBack(t, afterUpgrade, next.state)
	for _, n := range []string{"two.txt", "two.txt.manifest.json"} {
		if err := os.Rename(filepath.Join(safe, n), filepath.Join(setDir, n)); err != nil {
			t.Fatal(err)
		}
	}
	next.must("check")
	next.retnd("run")
	states = artifactStates(t, next)
	if states["nas/plain/two.txt"] != "REMOTE_RETAINED" {
		t.Errorf("going forward again should take the kept file back in: %v", states)
	}
	if states["nas/plain/three.txt"] != "FAILED" {
		t.Errorf("a file that arrived under 0.8.1 should be the cost of going forward again, FAILED: %v", states)
	}
	clearTheCollision(t, next, setDir, v081.path("rollback-aside"), "three.txt", "nas/plain/three.txt")
	states = artifactStates(t, next)
	noFailed(t, "this build after the runbook's step", states)
	if got, err := os.ReadFile(filepath.Join(setDir, "two.txt")); err != nil || string(got) != "the only copy is retnd's\n" {
		t.Errorf("the kept file did not come back intact: %q %v", got, err)
	}
}
