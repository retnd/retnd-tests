package incremental_test

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

const gateOffSentence = "the incremental (kopia) backup engine is turned off in this deployment by RETND_INCREMENTAL_ENGINE=0 in the environment"

func TestAFreshInstallReachesAVerifiedRestorePointFromTheDefaults_1707(t *testing.T) {
	d := newDeployment(t, cli, t.TempDir())
	src := d.path("sources", "docs")
	writeFile(t, filepath.Join(src, "a", "one.bin"), noise(1, 64<<10))
	writeFile(t, filepath.Join(src, "a", "b", "two.txt"), "two\n")

	create := d.retnd("backup-set", "create", "nas/docs",
		"--remote-type", "local", "--remote-path", src,
		"--state-database", d.state,
		"--repository-domain", "home",
		"--repository-isolation", "isolated",
		"--generate-repository-passphrase",
		"--repository-location", d.path("backups"))
	if create.code != 0 {
		t.Fatalf("on a deployment with no config.yaml yet, a create that answers the questions the wizard asks of a directory on this machine, the domain, its isolation, a generated passphrase and where the repository lives, has to succeed with nothing else, because the default engine for that source is the incremental one (FR-109) and its repository domain is declared by the same create (FR-112). It did not:\n%s", create)
	}
	if !strings.Contains(create.stdout, "engine: kopia") {
		t.Fatalf("the create did not say it chose the incremental engine for a local source\n%s", create)
	}
	if !strings.Contains(create.stdout, "never printed") || !strings.Contains(create.stdout, "DEGRADED") {
		t.Fatalf("the create did not say the generated passphrase is never printed and that the domain reads DEGRADED until it is exported and confirmed\n%s", create)
	}
	d.must("run")
	runs := succeeded(d.snapshots("nas/docs"))
	if len(runs) != 1 || runs[0].VerificationStatus != "passed" {
		t.Fatalf("the first run on the defaults left %d successful snapshot(s), want one verified restore point: %+v", len(runs), runs)
	}
	to := d.path("restore")
	d.must("snapshot", "restore", "nas/docs", "--to", to)
	sameTree(t, "the restore of the first point", src, to)
}

func TestTheIncrementalStoryFromTheFirstRunToACleanMachine_1707(t *testing.T) {
	d := newDeployment(t, cli, t.TempDir())
	plain := d.path("sources", "plain")
	writeFile(t, filepath.Join(plain, "first.txt"), "an artifact set beside the incremental one\n")
	backupRoot := d.path("backups", "plain")
	src := d.path("sources", "docs")
	writeFile(t, filepath.Join(src, "a", "one.bin"), noise(1, 192<<10))
	writeFile(t, filepath.Join(src, "a", "b", "two.txt"), "two\n")
	points := d.path("points")

	d.must("backup-set", "create", "nas/plain",
		"--remote-type", "local", "--remote-path", plain,
		"--engine", "artifact", "--local-path", backupRoot,
		"--completion-strategy", "stable", "--stable-for", "1s", "--read-only",
		"--state-database", d.state)
	domain := d.must("repository", "create", "home", "--isolation", "isolated", "--generate-passphrase")
	if !strings.Contains(domain.stdout, "DEGRADED") {
		t.Fatalf("a domain whose generated passphrase nobody exported has to read DEGRADED (FR-112)\n%s", domain)
	}
	create := d.must("backup-set", "create", "nas/docs",
		"--remote-type", "local", "--remote-path", src, "--repository-domain", "home")
	if !strings.Contains(create.stdout, "engine: kopia") {
		t.Fatalf("a create with no --engine for a local source has to take the incremental engine (FR-109)\n%s", create)
	}

	var taken []snapshotRun
	if !t.Run("a first full run", func(t *testing.T) {
		time.Sleep(1200 * time.Millisecond)
		d.must("run")
		runs := succeeded(d.snapshots("nas/docs"))
		if len(runs) != 1 {
			t.Fatalf("want one snapshot after the first run, have %+v", runs)
		}
		if runs[0].VerificationStatus != "passed" || !runs[0].LastKnownGood {
			t.Fatalf("the first snapshot is not a verified last known good: %+v", runs[0])
		}
		if runs[0].ContentReusedBytes == nil || *runs[0].ContentReusedBytes != 0 {
			t.Fatalf("a first run into an empty repository reused content: %+v", runs[0])
		}
		copyTree(t, src, filepath.Join(points, "1"))
		if names := d.artifactNames(); len(names) != 1 {
			t.Fatalf("the artifact set beside it did not retain its one file: %v", names)
		}
	}) {
		return
	}

	if !t.Run("three incremental runs", func(t *testing.T) {
		changes := []func(){
			func() { writeFile(t, filepath.Join(src, "a", "b", "two.txt"), "two, changed\n") },
			func() { writeFile(t, filepath.Join(src, "a", "three.bin"), noise(3, 48<<10)) },
			func() {
				if err := os.Remove(filepath.Join(src, "a", "one.bin")); err != nil {
					t.Fatal(err)
				}
				writeFile(t, filepath.Join(src, "c", "four.txt"), "four\n")
			},
		}
		for i, change := range changes {
			change()
			d.must("run")
			copyTree(t, src, filepath.Join(points, strconv.Itoa(i+2)))
			runs := succeeded(d.snapshots("nas/docs"))
			if len(runs) != i+2 {
				t.Fatalf("after incremental run %d there are %d snapshots, want %d", i+1, len(runs), i+2)
			}
			newest := runs[0]
			if newest.ContentReusedBytes == nil || *newest.ContentReusedBytes == 0 {
				t.Errorf("incremental run %d reused nothing from the repository: %+v", i+1, newest)
			}
			if newest.RepositoryBytesWritten == nil || newest.SourceBytesRead == nil || *newest.RepositoryBytesWritten >= *newest.SourceBytesRead {
				t.Errorf("incremental run %d wrote as much as it read, which is a full copy: %+v", i+1, newest)
			}
		}
		taken = succeeded(d.snapshots("nas/docs"))
	}) {
		return
	}

	if !t.Run("each of the four points restores byte for byte", func(t *testing.T) {
		for i := range taken {
			point := taken[len(taken)-1-i]
			to := d.path("restored", strconv.Itoa(i+1))
			d.must("snapshot", "restore", "nas/docs", "--snapshot", point.SnapshotID, "--to", to)
			sameTree(t, "point "+strconv.Itoa(i+1)+" ("+point.SnapshotID+")", filepath.Join(points, strconv.Itoa(i+1)), to)
		}
	}) {
		return
	}

	if !t.Run("a retention apply removes exactly what its plan named", func(t *testing.T) {
		plan := d.retentionPreview("nas/docs")
		var deletes, keeps []string
		for _, v := range plan {
			switch v.Action {
			case "DELETE":
				deletes = append(deletes, v.SnapshotID)
			case "KEEP":
				keeps = append(keeps, v.SnapshotID)
			}
		}
		if len(deletes) == 0 {
			t.Fatalf("four snapshots on one day under the default chain should leave something for retention to delete: %+v", plan)
		}
		d.must("snapshot", "retention", "apply", "nas/docs", "--acknowledge")
		left := map[string]bool{}
		for _, r := range succeeded(d.snapshots("nas/docs")) {
			left[r.SnapshotID] = true
		}
		for _, id := range deletes {
			if left[id] {
				t.Errorf("the plan named %s for deletion and it is still listed", id)
			}
		}
		for _, id := range keeps {
			if !left[id] {
				t.Errorf("the plan kept %s and the apply removed it", id)
			}
		}
		to := d.path("restored", "after-retention")
		d.must("snapshot", "restore", "nas/docs", "--to", to)
		sameTree(t, "the last known good after the apply", filepath.Join(points, "4"), to)
	}) {
		return
	}

	if !t.Run("maintenance runs a full window at the engine's own margins", func(t *testing.T) {
		d.daemonFor(4 * time.Second)
		run := d.must("repository", "maintenance", "run", "home", "--full")
		if !strings.Contains(run.stdout, "full maintenance finished") {
			t.Fatalf("a full window was asked for and not reported as finished\n%s", run)
		}
		record := d.maintenance("home")
		if record.Owner == "" || record.LastFullAt == "" || record.Failures != 0 || !record.Scheduled {
			t.Fatalf("the maintenance record does not show an owned, scheduled domain with a full window and no failure: %+v", record)
		}
		to := d.path("restored", "after-maintenance")
		d.must("snapshot", "restore", "nas/docs", "--to", to)
		sameTree(t, "the last known good after maintenance", filepath.Join(points, "4"), to)
	}) {
		return
	}

	if !t.Run("the kill switch stops the incremental set and leaves the artifact set running", func(t *testing.T) {
		before := len(succeeded(d.snapshots("nas/docs")))
		writeFile(t, filepath.Join(plain, "second.txt"), "written while the engine is off\n")
		time.Sleep(1200 * time.Millisecond)
		off := map[string]string{"RETND_INCREMENTAL_ENGINE": "0"}
		run := d.retndEnv(off, "run")
		if run.code == 0 || !strings.Contains(run.both(), gateOffSentence) {
			t.Fatalf("a run with the engine switched off has to refuse the incremental set with the gate sentence\n%s", run)
		}
		restore := d.retndEnv(off, "snapshot", "restore", "nas/docs", "--to", d.path("restored", "while-off"))
		if restore.code == 0 || !strings.Contains(restore.both(), "turned off in this deployment") {
			t.Fatalf("a restore with the engine switched off has to refuse with the same sentence\n%s", restore)
		}
		if names := d.artifactNames(); len(names) != 2 {
			t.Fatalf("the artifact set did not run while the incremental engine was off: %v", names)
		}
		if after := len(succeeded(d.snapshots("nas/docs"))); after != before {
			t.Fatalf("the engine was off and the snapshot count moved from %d to %d", before, after)
		}
	}) {
		return
	}

	t.Run("a clean machine recovers from the repository and the passphrase alone", func(t *testing.T) {
		exported := d.path("exported.passphrase")
		d.must("repository", "passphrase", "export", "home", "--to", exported)
		d.must("repository", "passphrase", "confirm-export", "home")

		clean := newDeployment(t, cli, t.TempDir())
		copyTree(t, backupRoot, clean.path("backups", "plain"))
		declare := []string{"backup-set", "create", "nas/docs",
			"--remote-type", "local", "--remote-path", clean.path("sources", "gone"),
			"--state-database", clean.state,
			"--repository-domain", "home",
			"--repository-isolation", "isolated",
			"--repository-passphrase-file", exported,
			"--repository-location", clean.path("backups", "plain"),
			"--no-verify"}
		refused := clean.retnd(declare...)
		if refused.code == 0 || !strings.Contains(refused.stderr, "already holds maintenance") || !strings.Contains(refused.stderr, "--repository-owner another-instance") {
			t.Fatalf("declaring the domain as this instance while the dead machine's maintenance claim stands has to be refused, and say so\n%s", refused)
		}
		clean.must(append(declare, "--repository-owner", "another-instance")...)

		found := succeeded(clean.snapshots("nas/docs"))
		if len(found) == 0 {
			t.Errorf("a machine holding only the repository and its passphrase lists none of the snapshots the repository holds, so the operator has no restore point to choose")
		}
		to := clean.path("restored")
		restore := clean.retnd("snapshot", "restore", "nas/docs", "--to", to)
		if restore.code != 0 {
			t.Fatalf("a restore of the newest point on a clean machine, from the repository and the passphrase alone, failed\n%s", restore)
		}
		sameTree(t, "the newest point restored on a clean machine", filepath.Join(points, "4"), to)
	})
}
