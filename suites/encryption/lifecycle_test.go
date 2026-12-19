package encryption_test

import (
	"regexp"
	"strings"
	"testing"
)

var (
	readsLine  = regexp.MustCompile(`(?m)^  would read [0-9.]+ (bytes|kB|MB|GB) from store_a \(the copies as stored\)$`)
	writesLine = regexp.MustCompile(`(?m)^  would write at most [0-9.]+ (bytes|kB|MB|GB) to store_b, and read it back once to verify it$`)
)

func backThreeUp(d *deployment) {
	d.backup("a.dump", 2)
	d.backup("b.dump", 1)
	d.backup("c.dump", 0)
	d.must("run")
}

func moveTierTo(d *deployment, medium string) {
	d.must("settings", "patch", "--tier-medium", "daily="+medium, "--acknowledge-medium-disclosure")
}

func TestAnExternalKeyIsKeptSupersededMovedRetiredAndForgotten_1517(t *testing.T) {
	d := newDeployment(t)
	r1, r2 := d.key("r1.txt"), d.key("r2.txt")

	set := d.must("encryption", "policy", "patch", "--mode", "required", "--external-file", r1)
	expect(t, "naming the first provider", set, 0, "key provider: external key from file "+r1)

	backThreeUp(d)
	k1 := d.keyWith("active")
	if k1.copies != 3 {
		t.Fatalf("the first key records %d copies, want 3", k1.copies)
	}

	kept := d.must("encryption", "policy", "patch", "--external-file", r2, "--keep-previous")
	expect(t, "moving the provider and keeping the old reference", kept, 0,
		"key provider: external key from file "+r2, "kept for reading only:", "[0] file "+r1)

	d.backup("d.dump", 0)
	d.must("run")
	var k2 keyRow
	for _, k := range d.keys() {
		if k.id != k1.id {
			k2 = k
		}
	}
	if k2.id == "" || k2.status != "active" || k2.copies != 1 {
		t.Fatalf("a backup made after the provider moved should land under a second active key with one copy, have %+v", d.keys())
	}

	sup := d.retnd("encryption", "key", "supersede", k1.id)
	expect(t, "superseding the first key", sup, 0, k1.id+": superseded", "3 ACTIVE copies")

	list := d.must("encryption", "key", "list")
	expect(t, "the backlog after the supersede", list, 0,
		"3 ACTIVE copies are still under keys that are no longer written under ("+k1.id+": 3).",
		"retnd encryption reencrypt --key <id> --dry-run")

	early := d.must("encryption", "reencrypt", "--key", k1.id, "--dry-run")
	expect(t, "the dry run while the daily tier still selects store_a", early, 0,
		"production/pg/a.dump on store_a: refused (tier_still_selects)",
		"production/pg/b.dump on store_a: refused (tier_still_selects)",
		"retnd settings patch --tier-medium NAME=store_b",
		"dry run: 1 would be re-encrypted, 2 refused; nothing was changed")
	if after := d.keyWith("superseded"); after.copies != 3 {
		t.Errorf("a refused dry run moved copies: the superseded key records %d, want 3", after.copies)
	}

	moveTierTo(d, "store_b")
	dry := d.must("encryption", "reencrypt", "--key", k1.id, "--dry-run")
	expect(t, "the dry run", dry, 0,
		"production/pg/a.dump on store_a: would be re-encrypted onto store_b (read from the old copy)",
		"production/pg/b.dump on store_a: would be re-encrypted onto store_b (read from the old copy)",
		"production/pg/c.dump on store_a: would be re-encrypted onto store_b (read from the old copy)",
		"dry run: 3 would be re-encrypted, 0 refused; nothing was changed")
	if !readsLine.MatchString(dry.stdout) || !writesLine.MatchString(dry.stdout) {
		t.Errorf("the dry run should say what it would read from store_a and write to store_b:\n%s", dry.stdout)
	}
	if after := d.keyWith("superseded"); after.copies != 3 {
		t.Errorf("a dry run moved copies: the superseded key records %d, want 3", after.copies)
	}

	run := d.retnd("encryption", "reencrypt", "--key", k1.id, "--to", "store_b")
	expect(t, "the run", run, 0, "reencrypt: 3 planned, 0 resumed, 3 completed, 0 abandoned, 0 refused")

	for _, k := range d.keys() {
		switch k.id {
		case k1.id:
			if k.copies != 0 {
				t.Errorf("the superseded key still records %d copies after the run", k.copies)
			}
		case k2.id:
			if k.copies != 4 {
				t.Errorf("the active key records %d copies after the run, want 4", k.copies)
			}
		}
	}

	for name, medium := range map[string]string{"a.dump": "store_b", "b.dump": "store_b", "c.dump": "store_b", "d.dump": "store_a"} {
		verify := d.retnd("encryption", "verify", "production/pg/"+name, "--medium", medium, "--allow-egress")
		expect(t, "verifying "+name+" on "+medium, verify, 0, "decrypt-verify: 1 passed, 0 failed, 0 could not be checked, 0 refused")
	}

	retire := d.retnd("encryption", "key", "retire", k1.id)
	expect(t, "retiring the drained key", retire, 0, k1.id+": retired", "0 ACTIVE copies")

	forget := d.retnd("encryption", "policy", "patch", "--forget-previous", "0")
	expect(t, "forgetting the kept reference", forget, 0, "key provider: external key from file "+r2)
	if strings.Contains(forget.stdout, "kept for reading only") {
		t.Errorf("the kept reference is still listed:\n%s", forget.stdout)
	}
	if final := d.keyWith("retired"); final.id != k1.id {
		t.Errorf("the retired key is %s, want %s", final.id, k1.id)
	}
}
