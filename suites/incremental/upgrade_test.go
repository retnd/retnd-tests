package incremental_test

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/retnd/retnd-tests/tools/getbuild"
)

const release081 = "a2b0ee26ccf69c8a0f28a410339fbffe4e9cc4ed"

const gateDisabledSentence081 = "the incremental (kopia) backup engine is disabled in this deployment"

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
	if !t.Run("this build starts on the 0.8.1 state directory and config", func(t *testing.T) {
		writeFile(t, filepath.Join(plain, "two.txt"), "retained after the upgrade\n")
		time.Sleep(1200 * time.Millisecond)
		next.must("check")
		next.daemonFor(4 * time.Second)
		next.must("run")
		upgraded = succeeded(next.snapshots("nas/docs"))
		if len(upgraded) == 0 {
			t.Fatalf("the incremental set declared under 0.8.1 took no snapshot once the gate resolved on")
		}
		if names := next.artifactNames(); len(names) != 2 {
			t.Fatalf("after the upgrade the artifact set holds %v, want both files", names)
		}
		now, err := os.ReadFile(next.config)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(now, written) {
			t.Errorf("starting and running this build rewrote the configuration 0.8.1 wrote, so the way back is no longer the file it left:\n--- before\n%s\n--- after\n%s", written, now)
		}
	}) {
		return
	}

	t.Run("0.8.1 starts again on what this build left", func(t *testing.T) {
		writeFile(t, filepath.Join(plain, "three.txt"), "retained after the rollback\n")
		time.Sleep(1200 * time.Millisecond)
		v081.must("check")
		run := v081.retnd("run")
		if !strings.Contains(run.both(), gateDisabledSentence081) {
			t.Errorf("after the rollback 0.8.1 should refuse the incremental set with its one sentence\n%s", run)
		}
		if names := v081.artifactNames(); len(names) != 3 {
			t.Errorf("after the rollback the artifact set holds %v, want all three files", names)
		}
		enabled := map[string]string{"RETND_INCREMENTAL_ENGINE": "1"}
		list := v081.retndEnv(enabled, "snapshot", "list", "nas/docs")
		for _, s := range upgraded {
			if !strings.Contains(list.stdout, s.SnapshotID) {
				t.Errorf("0.8.1 with its engine enabled does not list snapshot %s this build took\n%s", s.SnapshotID, list)
			}
		}
		to := v081.path("restored-by-081")
		restore := v081.retndEnv(enabled, "snapshot", "restore", "nas/docs", "--snapshot", upgraded[0].SnapshotID, "--to", to)
		if restore.code != 0 {
			t.Fatalf("0.8.1 could not restore a snapshot this build wrote\n%s", restore)
		}
		sameTree(t, "a snapshot this build took, restored by 0.8.1", docs, to)
		again := succeeded(next.snapshots("nas/docs"))
		if len(again) < len(upgraded) {
			t.Errorf("this build lists %d snapshots after the rollback and back, it had %d", len(again), len(upgraded))
		}
	})
}
