package encryption_test

import "testing"

func TestAManagedKeyIsRotatedItsCopiesMovedAndTheOldKeyRetired_1517(t *testing.T) {
	d := newDeployment(t)
	d.must("encryption", "key", "create")
	d.must("encryption", "policy", "patch", "--mode", "required", "--managed")
	backThreeUp(d)
	k1 := d.keyWith("active")

	rotated := d.retnd("encryption", "key", "rotate")
	expect(t, "rotating", rotated, 0)
	k1 = d.keyWith("superseded")
	d.keyWith("active")

	moveTierTo(d, "store_b")

	t.Run("the dry run states the bytes it would read and write", func(t *testing.T) {
		dry := d.must("encryption", "reencrypt", "--key", k1.id, "--dry-run")
		expect(t, "the dry run", dry, 0, "dry run: 3 would be re-encrypted, 0 refused; nothing was changed")
		if !readsLine.MatchString(dry.stdout) || !writesLine.MatchString(dry.stdout) {
			t.Errorf("the dry run should say what it would read from store_a and write to store_b:\n%s", dry.stdout)
		}
	})

	t.Run("the retire refusal names the dry run", func(t *testing.T) {
		retire := d.retnd("encryption", "key", "retire", k1.id)
		expect(t, "retiring before the copies moved", retire, 1,
			"3 ACTIVE copies still record it",
			"retnd encryption reencrypt --key "+k1.id+" --dry-run")
	})

	run := d.retnd("encryption", "reencrypt", "--key", k1.id, "--to", "store_b")
	expect(t, "the run", run, 0, "reencrypt: 3 planned, 0 resumed, 3 completed, 0 abandoned, 0 refused")

	retired := d.retnd("encryption", "key", "retire", k1.id)
	expect(t, "retiring after the move", retired, 0, k1.id+": retired")
}
