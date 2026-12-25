package incremental_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func s3Env(t *testing.T) (endpoint, user, password, data string) {
	t.Helper()
	endpoint = os.Getenv("RETND_S3_ENDPOINT")
	if endpoint == "" {
		t.Skip("RETND_S3_ENDPOINT names no S3 server, and these cases need one")
	}
	return endpoint, os.Getenv("RETND_S3_USER"), os.Getenv("RETND_S3_PASSWORD"), os.Getenv("RETND_S3_DATA")
}

func configWithAMedium(root, endpoint, bucket string) string {
	set := func(id, mode string, readOnly bool) []string {
		lines := []string{
			"      - id: " + id,
			"        engine: artifact",
			"        remote:",
			"          type: local",
			"        remote_path: " + filepath.Join(root, "sources", id),
			"        local_path: " + filepath.Join(root, "backups", id),
			"        stale_after: 48h",
			"        completion:",
			"          strategy: stable",
			"          stable_for: 1s",
			"          delete_safety_delay: 1s",
		}
		if readOnly {
			lines = append(lines, "        read_only: true")
		}
		if mode != "" {
			lines = append(lines, "        retained_copy_encryption:", "          mode: "+mode)
		}
		return lines
	}
	lines := []string{
		"poll_interval: 1h",
		"state:",
		"  database: " + filepath.Join(root, "state", "state.db"),
		"retained_copy_encryption:",
		"  mode: required",
		"  key_provider:",
		"    managed: true",
		"storage_mediums:",
		"  - id: store_a",
		"    type: s3",
		"    bucket: " + bucket,
		"    region: us-east-1",
		"    endpoint: " + endpoint,
		"    credentials:",
		"      file: " + filepath.Join(root, "a.creds"),
		"sources:",
		"  - id: nas",
		"    backup_sets:",
	}
	lines = append(lines, set("enc", "", false)...)
	lines = append(lines, set("plainoff", "off", false)...)
	lines = append(lines, set("encro", "", true)...)
	lines = append(lines, set("plainro", "off", true)...)
	lines = append(lines,
		"retention:",
		"  timezone: UTC",
		"  week_starts_on: monday",
		"  tiers:",
		"    - {name: daily, granularity: day, keep: 7, medium: store_a}",
		"",
	)
	return strings.Join(lines, "\n")
}

type mediumDeployment struct {
	v081, next *deployment
	root       string
	data       string
	bucket     string
	rb         *runbook
}

func (m *mediumDeployment) cycles(d *deployment) {
	for i := 0; i < 3; i++ {
		d.retnd("run")
		time.Sleep(1500 * time.Millisecond)
	}
}

func upgradedWithAMedium(t *testing.T, bucket string) *mediumDeployment {
	t.Helper()
	endpoint, user, password, data := s3Env(t)
	old := build081(t)
	root := t.TempDir()
	v081 := newDeployment(t, old, root)
	next := newDeployment(t, cli, root)
	m := &mediumDeployment{v081: v081, next: next, root: root, data: data, bucket: bucket}
	sets := []string{"enc", "plainoff", "encro", "plainro"}
	for _, s := range sets {
		if err := os.MkdirAll(v081.path("sources", s), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	creds := "[default]\naws_access_key_id = " + user + "\naws_secret_access_key = " + password + "\n"
	if err := os.WriteFile(v081.path("a.creds"), []byte(creds), 0o600); err != nil {
		t.Fatal(err)
	}
	writeFile(t, v081.config, configWithAMedium(root, endpoint, bucket))
	time.Sleep(1200 * time.Millisecond)
	v081.must("check")
	v081.must("encryption", "key", "create")
	for i, s := range sets {
		writeFile(t, v081.path("sources", s, "one.dump"), noise(byte(1+i), 40<<10))
	}
	time.Sleep(1200 * time.Millisecond)
	m.cycles(v081)

	next.must("check")
	next.daemonFor(4 * time.Second)
	for i, s := range sets {
		writeFile(t, v081.path("sources", s, "two.dump"), noise(byte(11+i), 40<<10))
	}
	time.Sleep(1200 * time.Millisecond)
	m.cycles(next)

	states := artifactStates(t, next)
	for _, id := range []string{"nas/enc/one.dump", "nas/enc/two.dump", "nas/plainoff/one.dump", "nas/plainoff/two.dump"} {
		if states[id] != "COMPLETE" {
			t.Fatalf("%s is %q after the upgrade, want COMPLETE: %v", id, states[id], states)
		}
	}
	for _, id := range []string{"nas/encro/two.dump", "nas/plainro/two.dump"} {
		if states[id] != "REMOTE_RETAINED" {
			t.Fatalf("%s is %q after the upgrade, want REMOTE_RETAINED: %v", id, states[id], states)
		}
	}
	if out := next.must("encryption", "verify", "nas/enc/two.dump", "--medium", "store_a", "--allow-egress").stdout; !strings.Contains(out, "1 passed, 0 failed") {
		t.Fatalf("the encrypted copy made after the upgrade doesn't verify\n%s", out)
	}
	m.rb = newRunbook(t, v081, next)
	return m
}

func (m *mediumDeployment) stillThere(t *testing.T, who string, ids ...string) {
	t.Helper()
	for _, id := range ids {
		if _, err := os.Stat(filepath.Join(m.data, m.bucket, id, "xl.meta")); err != nil {
			t.Errorf("%s: the copy of %s on the medium is gone: %v", who, id, err)
		}
	}
}

func TestARollbackWithoutTheRebuildKeepsEncryptedAndOffsiteSetsAndGoesForwardAgain_1707(t *testing.T) {
	m := upgradedWithAMedium(t, "bucket-b")
	v081, next := m.v081, m.next

	m.rb.run("runbook6-swap", v081)
	v081.must("check")
	m.cycles(v081)

	states := artifactStates(t, v081)
	for _, id := range []string{"nas/enc/two.dump", "nas/plainoff/two.dump"} {
		if _, listed := states[id]; listed {
			t.Errorf("0.8.1 lists %s as %q, and it should know nothing of a file whose source is gone: %v", id, states[id], states)
		}
	}
	for _, id := range []string{"nas/enc/one.dump", "nas/plainoff/one.dump"} {
		if states[id] != "COMPLETE" {
			t.Errorf("%s is %q under 0.8.1, want COMPLETE: %v", id, states[id], states)
		}
	}
	for _, id := range []string{"nas/encro/two.dump", "nas/plainro/two.dump"} {
		if states[id] != "FAILED" {
			t.Errorf("%s is %q under 0.8.1 before the per-file step, want FAILED: %v", id, states[id], states)
		}
	}
	m.stillThere(t, "after the rollback without a rebuild", "nas/enc/two.dump", "nas/plainoff/two.dump")
	if out := v081.must("encryption", "verify", "nas/enc/one.dump", "--medium", "store_a", "--allow-egress").stdout; !strings.Contains(out, "1 passed, 0 failed") {
		t.Errorf("0.8.1 can't open the encrypted copy it made before the upgrade\n%s", out)
	}

	for _, set := range []string{"encro", "plainro"} {
		m.rb.perFile(v081, set, "two.dump")
		if again := m.rb.perFile(v081, set, "two.dump"); again.code == 0 || !strings.Contains(again.both(), "is already there") {
			t.Errorf("the per-file step run a second time should say the name is already in rollback-aside and stop\n%s", again)
		}
	}
	v081.retnd("run")
	noFailed(t, "0.8.1 after the per-file step", artifactStates(t, v081))

	m.rb.run("runbook6-forward", v081)
	if second := m.rb.try("runbook6-forward", v081, nil); second.code == 0 {
		t.Errorf("going forward a second time should refuse\n%s", second)
	}
	next.must("check")
	next.daemonFor(4 * time.Second)
	m.cycles(next)
	after := artifactStates(t, next)
	for _, id := range []string{"nas/enc/one.dump", "nas/enc/two.dump", "nas/plainoff/one.dump", "nas/plainoff/two.dump"} {
		if after[id] != "COMPLETE" {
			t.Errorf("%s is %q going forward again, want COMPLETE: %v", id, after[id], after)
		}
	}
	for _, id := range []string{"nas/encro/two.dump", "nas/plainro/two.dump"} {
		if after[id] != "REMOTE_RETAINED" {
			t.Errorf("%s is %q going forward again, want REMOTE_RETAINED: %v", id, after[id], after)
		}
	}
	for _, id := range []string{"nas/enc/one.dump", "nas/enc/two.dump"} {
		if out := next.must("encryption", "verify", id, "--medium", "store_a", "--allow-egress").stdout; !strings.Contains(out, "1 passed, 0 failed") {
			t.Errorf("going forward again, %s doesn't verify\n%s", id, out)
		}
	}
	if out := next.must("encryption", "copies", "nas/plainoff/two.dump").stdout; !strings.Contains(out, "store_a: plaintext") {
		t.Errorf("the plaintext copy on the medium isn't known going forward again\n%s", out)
	}
}

func TestTheRebuildMarksARolledBackFileOnAMediumLostAndThatIsWhyTheRunbookSaysSkipIt_1707(t *testing.T) {
	m := upgradedWithAMedium(t, "bucket-a")
	v081, next := m.v081, m.next

	m.rb.run("runbook6-swap", v081)
	v081.must("check")
	rebuilt := m.rb.run("runbook6-rebuild", v081)
	if !strings.Contains(rebuilt.stdout, "reports and does not adopt") {
		t.Errorf("the rebuild should say it does not adopt the copy on the medium\n%s", rebuilt)
	}
	m.cycles(v081)

	states := artifactStates(t, v081)
	for _, id := range []string{"nas/enc/two.dump", "nas/plainoff/two.dump"} {
		if states[id] != "QUARANTINED_LOST" {
			t.Errorf("%s is %q under 0.8.1 after the rebuild, the runbook says QUARANTINED_LOST: %v", id, states[id], states)
		}
	}
	for _, id := range []string{"nas/encro/two.dump", "nas/plainro/two.dump"} {
		if states[id] != "REMOTE_RETAINED" {
			t.Errorf("%s is %q under 0.8.1 after the rebuild, want REMOTE_RETAINED: %v", id, states[id], states)
		}
	}
	m.stillThere(t, "after the rebuild", "nas/enc/two.dump", "nas/plainoff/two.dump")

	next.must("check")
	next.daemonFor(4 * time.Second)
	m.cycles(next)
	if after := artifactStates(t, next); after["nas/enc/two.dump"] != "QUARANTINED_LOST" {
		t.Errorf("this build started on the rebuilt journal should still say QUARANTINED_LOST: %v", after)
	}
	m.stillThere(t, "after going forward on the rebuilt journal", "nas/enc/two.dump", "nas/plainoff/two.dump")
}
