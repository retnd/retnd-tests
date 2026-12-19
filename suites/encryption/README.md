# Encryption: the external key lifecycle, end to end

This suite drives a real `retnd` against two real S3 servers (MinIO, in containers) and nothing else.
It exists because Suite A has no S3 endpoint and a fixture may not carry key material, so no case over
there can make an encrypted retained copy, and the key lifecycle only means something once copies exist.

```sh
go test ./suites/encryption -count=1                # or: make suite-d
```

It needs a docker daemon and refuses to start without one. A missing daemon is a failure here, never a skip.

## What each case does

Every case builds its own deployment under `.work/`: one backup set, a daily tier on `store_a`, a second
medium `store_b` on its own server, and age identities it generates at run time (nothing key-shaped is
checked in). Backups are dated one day apart so the daily tier keeps all three. `retnd run` carries them to
`store_a`, encrypted.

| Case | What it pins |
|---|---|
| `TestAnExternalKeyIsKeptSupersededMovedRetiredAndForgotten_1517` | the whole external lifecycle in order: keep the old reference, a new backup lands under the new key, supersede, the dry run with its byte lines, the re-encrypt onto the second medium, every copy decrypt-verifies, retire, forget |
| `TestStepsTakenOutOfOrderAreRefusedAndChangeNothing_1517` | supersede before the provider moved, retire an active external key, forget before the copies moved and retire before the copies moved are each refused, name what stands in the way, and leave the registry and the kept list as they were |
| `TestAnInterruptedReencryptLeavesTheSourceIntactAndTheNextRunFinishesIt_1517` | a run stopped with SIGINT while the destination does not answer abandons the move by name, leaves every source copy decrypt-verifying, and the next run finishes it |
| `TestAManagedKeyIsRotatedItsCopiesMovedAndTheOldKeyRetired_1517` | the managed path: rotate, `reencrypt --key`, retire. It passes on a build from before the external lifecycle except for two subtests, the dry run's byte lines and the retire refusal naming the dry run, which are its red |

## Against which build

`build-under-test.json` decides, as everywhere in this repository. At the pin that was current when this
landed (`565946c`, the 0.8.0 tree) the three external cases fail outright (no `--keep-previous`, no
`key supersede`) and the managed case fails on exactly its two subtests. At a build from the tree that has
the lifecycle they all pass.

## Two things the runs taught me

- Re-encrypting onto another medium only finishes cleanly when the retention tier already points at that
  medium. While a tier still selects the old copy on `store_a`, the run writes and verifies the new copy,
  then refuses to delete the old one (`SOURCE_DELETE_PENDING`) and exits 1. Each case moves the tier first
  with `settings patch --tier-medium daily=store_b`.
- A key shows up in `key list` only after something has resolved it, so a deployment with an external key
  and no copies lists no key at all. That is why none of this can be a Suite A case.
