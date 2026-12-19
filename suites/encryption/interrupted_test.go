package encryption_test

import (
	"testing"
	"time"
)

func TestAnInterruptedReencryptLeavesTheSourceIntactAndTheNextRunFinishesIt_1517(t *testing.T) {
	d := newDeployment(t)
	r1, r2 := d.key("r1.txt"), d.key("r2.txt")
	d.must("encryption", "policy", "patch", "--mode", "required", "--external-file", r1)
	backThreeUp(d)
	k1 := d.keyWith("active")
	d.must("encryption", "policy", "patch", "--external-file", r2, "--keep-previous")
	d.must("encryption", "key", "supersede", k1.id)
	moveTierTo(d, "store_b")

	d.b.pause(t)
	t.Cleanup(func() { _ = unpauseQuietly(d.b) })
	stopped := d.retndInterruptedAfter("mode: direct", 3*time.Second, func() { d.b.unpause(t) }, "encryption", "reencrypt", "--key", k1.id, "--to", "store_b")
	expect(t, "the interrupted run", stopped, 1,
		"ABANDONED: cancelled before the encrypted copy was verified; the copy it was made from was not touched",
		"run it again to carry on")
	if k := d.keyWith("superseded"); k.id != k1.id || k.copies != 3 {
		t.Errorf("the interrupted run changed the old key's copies: %+v", k)
	}
	for _, name := range []string{"a.dump", "b.dump", "c.dump"} {
		verify := d.retnd("encryption", "verify", "production/pg/"+name, "--medium", "store_a", "--allow-egress")
		expect(t, "the source copy of "+name+" after the interruption", verify, 0, "decrypt-verify: 1 passed, 0 failed, 0 could not be checked, 0 refused")
	}

	finished := d.retnd("encryption", "reencrypt", "--key", k1.id, "--to", "store_b")
	expect(t, "the next run", finished, 0, "3 planned", "0 abandoned", "0 refused")
	for _, k := range d.keys() {
		if k.id == k1.id && k.copies != 0 {
			t.Errorf("the next run left %d copies under the old key", k.copies)
		}
	}
	retire := d.retnd("encryption", "key", "retire", k1.id)
	expect(t, "retiring after the next run", retire, 0, k1.id+": retired")
}
