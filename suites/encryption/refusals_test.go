package encryption_test

import "testing"

func TestStepsTakenOutOfOrderAreRefusedAndChangeNothing_1517(t *testing.T) {
	d := newDeployment(t)
	r1, r2 := d.key("r1.txt"), d.key("r2.txt")
	d.must("encryption", "policy", "patch", "--mode", "required", "--external-file", r1)
	backThreeUp(d)
	k1 := d.keyWith("active")

	early := d.retnd("encryption", "key", "supersede", k1.id)
	expect(t, "superseding before the provider moved", early, 1,
		"a key provider still yields this key",
		"the deployment's key provider (file "+r1+") still yields key "+k1.id,
		"retnd encryption policy patch --external-file NEW --keep-previous")
	if still := d.keyWith("active"); still.id != k1.id {
		t.Errorf("the refused supersede changed the registry: %+v", d.keys())
	}

	active := d.retnd("encryption", "key", "retire", k1.id)
	expect(t, "retiring an external key that is still active", active, 1,
		"is an external key that is still active; supersede it first: `retnd encryption key supersede "+k1.id+"`")

	d.must("encryption", "policy", "patch", "--external-file", r2, "--keep-previous")
	d.must("encryption", "key", "supersede", k1.id)

	forget := d.retnd("encryption", "policy", "patch", "--forget-previous", "0")
	expect(t, "forgetting the kept reference before the copies moved", forget, 1,
		"the reference at index 0 (file "+r1+") still opens 3 ACTIVE copies under key "+k1.id,
		"retnd encryption reencrypt --key "+k1.id+" --dry-run")
	if listed := d.must("encryption", "policy"); listed.stdout == "" || !contains(listed.stdout, "[0] file "+r1) {
		t.Errorf("the refused forget removed the kept reference:\n%s", listed.stdout)
	}

	retire := d.retnd("encryption", "key", "retire", k1.id)
	expect(t, "retiring before the copies moved", retire, 1,
		"refusing to retire key "+k1.id+", 3 ACTIVE copies still record it",
		"production/pg/a.dump on store_a",
		"retnd encryption reencrypt --key "+k1.id+" --dry-run")

	if k := d.keyWith("superseded"); k.id != k1.id || k.copies != 3 {
		t.Errorf("the refusals changed the superseded key: %+v", k)
	}
}
