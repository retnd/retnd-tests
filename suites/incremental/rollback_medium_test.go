package incremental_test

import (
	"bytes"
	"crypto/sha256"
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
	set := func(id, mode string, readOnly, localOnly bool) []string {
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
		if localOnly {
			lines = append(lines,
				"        retention:",
				"          timezone: UTC",
				"          week_starts_on: monday",
				"          tiers:",
				"            - {name: daily, granularity: day, keep: 7}",
			)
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
	lines = append(lines, set("enc", "", false, false)...)
	lines = append(lines, set("plainoff", "off", false, false)...)
	lines = append(lines, set("mov", "off", false, true)...)
	lines = append(lines, set("ro", "off", true, false)...)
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

var mediumSets = []string{"enc", "plainoff", "mov", "ro"}

type mediumDeployment struct {
	t          *testing.T
	v081, next *deployment
	root       string
	data       string
	bucket     string
	rb         *runbook
}

func (m *mediumDeployment) cycles(d *deployment) {
	t := m.t
	for i := 0; i < 3; i++ {
		r := d.retnd("run")
		for _, l := range strings.Split(r.both(), "\n") {
			if strings.Contains(l, "\"level\":\"ERROR\"") || strings.HasPrefix(l, "retnd:") {
				t.Logf("cycle %d: %.500s", i, l)
			}
		}
		time.Sleep(1500 * time.Millisecond)
	}
}

func (m *mediumDeployment) sourceAll(name string, seed byte, daysAgo int) {
	for i, s := range mediumSets {
		path := m.v081.path("sources", s, name)
		writeFile(m.t, path, noise(seed+byte(i), 40<<10))
		at := time.Now().Add(-time.Duration(daysAgo)*24*time.Hour - time.Hour)
		if err := os.Chtimes(path, at, at); err != nil {
			m.t.Fatal(err)
		}
	}
}

func (m *mediumDeployment) object(set, name string) string {
	return filepath.Join(m.data, m.bucket, "nas", set, name, "xl.meta")
}

func (m *mediumDeployment) fingerprint(set, name string) [32]byte {
	raw, err := os.ReadFile(m.object(set, name))
	if err != nil {
		m.t.Fatalf("the copy of nas/%s/%s on the medium is gone: %v", set, name, err)
	}
	return sha256.Sum256(raw)
}

func (m *mediumDeployment) holdsPlaintext(set, name string, seed byte) bool {
	raw, err := os.ReadFile(m.object(set, name))
	return err == nil && bytes.Contains(raw, []byte(noise(seed, 40<<10)))
}

func upgradedWithEveryKindOfSet(t *testing.T, bucket string) *mediumDeployment {
	t.Helper()
	endpoint, user, password, data := s3Env(t)
	old := build081(t)
	root := t.TempDir()
	v081 := newDeployment(t, old, root)
	next := newDeployment(t, cli, root)
	m := &mediumDeployment{t: t, v081: v081, next: next, root: root, data: data, bucket: bucket}
	for _, s := range mediumSets {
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
	m.sourceAll("one.dump", 1, 6)
	time.Sleep(1200 * time.Millisecond)
	m.cycles(v081)
	m.sourceAll("late.dump", 21, 5)
	time.Sleep(1200 * time.Millisecond)
	v081.retnd("run")

	next.must("check")
	next.daemonFor(4 * time.Second)
	m.sourceAll("new.dump", 11, 4)
	time.Sleep(1200 * time.Millisecond)
	m.cycles(next)

	states := artifactStates(t, next)
	t.Logf("after the upgrade: %v", states)
	for _, s := range []string{"enc", "plainoff"} {
		for _, n := range []string{"one.dump", "late.dump", "new.dump"} {
			if got := states["nas/"+s+"/"+n]; got != "COMPLETE" {
				t.Fatalf("nas/%s/%s is %q after the upgrade, want COMPLETE: %v", s, n, got, states)
			}
			m.fingerprint(s, n)
		}
	}
	if out := next.must("encryption", "verify", "nas/enc/new.dump", "--medium", "store_a", "--allow-egress").stdout; !strings.Contains(out, "1 passed, 0 failed") {
		t.Fatalf("the encrypted copy made after the upgrade doesn't verify\n%s", out)
	}
	m.rb = newRunbook(t, v081, next)
	return m
}

func (m *mediumDeployment) allVerify(who string) {
	m.t.Helper()
	for _, n := range []string{"one.dump", "late.dump", "new.dump"} {
		out := m.next.retnd("encryption", "verify", "nas/enc/"+n, "--medium", "store_a", "--allow-egress")
		if !strings.Contains(out.stdout, "1 passed, 0 failed") {
			m.t.Errorf("%s: nas/enc/%s doesn't decrypt-verify\n%s", who, n, out)
		}
	}
}

func TestTheRebuildRunsForEverySetAndNothingOnTheMediumIsTouchedWhenANameIsReused_1707(t *testing.T) {
	m := upgradedWithEveryKindOfSet(t, "bucket-a")
	v081, next := m.v081, m.next
	before := map[string][32]byte{}
	for _, s := range []string{"enc", "plainoff"} {
		for _, n := range []string{"one.dump", "late.dump", "new.dump"} {
			before[s+"/"+n] = m.fingerprint(s, n)
		}
	}
	unchanged := func(who string) {
		t.Helper()
		for key, want := range before {
			s, n, _ := strings.Cut(key, "/")
			if got := m.fingerprint(s, n); got != want {
				t.Errorf("%s: the copy of nas/%s on the medium was overwritten", who, key)
			}
		}
		for i, s := range []string{"plainoff"} {
			_ = i
			for n, seed := range map[string]byte{"one.dump": 2, "late.dump": 22, "new.dump": 12} {
				if !m.holdsPlaintext(s, n, seed) {
					t.Errorf("%s: the plaintext copy of nas/%s/%s no longer holds the bytes it was given", who, s, n)
				}
			}
		}
	}

	m.rb.run("runbook6-swap", v081)
	v081.must("check")
	rebuilt := m.rb.run("runbook6-rebuild", v081)
	if !strings.Contains(rebuilt.stdout, "reports and does not adopt") {
		t.Errorf("the rebuild should say it does not adopt the copies on the medium\n%s", rebuilt)
	}
	m.cycles(v081)
	states := artifactStates(t, v081)
	t.Logf("0.8.1 after the rebuild: %v", states)
	for _, s := range []string{"enc", "plainoff"} {
		for _, n := range []string{"late.dump", "new.dump"} {
			if got := states["nas/"+s+"/"+n]; !strings.HasPrefix(got, "QUARANTINED") {
				t.Errorf("nas/%s/%s is %q under 0.8.1 after the rebuild, the runbook says QUARANTINED or QUARANTINED_LOST: %v", s, n, got, states)
			}
		}
	}
	for _, id := range []string{"nas/mov/new.dump", "nas/mov/late.dump"} {
		if states[id] != "COMPLETE" {
			t.Errorf("%s is %q under 0.8.1 after the rebuild, want COMPLETE: %v", id, states[id], states)
		}
	}
	for _, id := range []string{"nas/ro/new.dump", "nas/ro/late.dump"} {
		if states[id] != "REMOTE_RETAINED" {
			t.Errorf("%s is %q under 0.8.1 after the rebuild, want REMOTE_RETAINED: %v", id, states[id], states)
		}
	}
	unchanged("after the rebuild and three cycles of 0.8.1")

	m.sourceAll("three.dump", 31, 3)
	time.Sleep(1200 * time.Millisecond)
	m.cycles(v081)
	t.Logf("0.8.1 meanwhile: %v", artifactStates(t, v081))
	m.sourceAll("new.dump", 41, 2)
	m.sourceAll("late.dump", 51, 1)
	m.sourceAll("one.dump", 61, 0)
	time.Sleep(1200 * time.Millisecond)
	m.cycles(v081)
	t.Logf("0.8.1 after the names were reused: %v", artifactStates(t, v081))
	unchanged("after the source wrote the same names again")

	m.rb.run("runbook6-forward", v081)
	next.must("check")
	next.daemonFor(4 * time.Second)
	m.cycles(next)
	after := artifactStates(t, next)
	t.Logf("new build, going forward: %v", after)
	unchanged("going forward")
	m.allVerify("going forward")
	for _, s := range []string{"enc", "plainoff"} {
		for _, n := range []string{"one.dump", "late.dump", "new.dump"} {
			if got := after["nas/"+s+"/"+n]; got != "COMPLETE" {
				t.Errorf("nas/%s/%s is %q going forward, the forward block should clear the label: %v", s, n, got, after)
			}
		}
	}

	back := next.retnd("catalog", "rebuild")
	t.Logf("the rebuild with the new build:\n%s", back)
	t.Logf("new build after that rebuild: %v", artifactStates(t, next))
	unchanged("after the rebuild with the new build")
}
