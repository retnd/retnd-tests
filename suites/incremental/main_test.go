package incremental_test

import (
	"flag"
	"fmt"
	"os"
	"testing"

	"github.com/retnd/retnd-tests/tools/getbuild"
)

var (
	cli      string
	repoRoot string
	checkout string
)

func TestMain(m *testing.M) {
	flag.Parse()
	if err := setup(); err != nil {
		fmt.Fprintln(os.Stderr, "EPIC W suite setup:", err)
		os.Exit(1)
	}
	os.Exit(m.Run())
}

func setup() error {
	root, err := getbuild.RepoRoot(".")
	if err != nil {
		return err
	}
	pin, err := getbuild.LoadPin(root)
	if err != nil {
		return err
	}
	build, err := getbuild.Resolve(root, pin)
	if err != nil {
		return err
	}
	info, err := getbuild.Handshake(build)
	if err != nil {
		return err
	}
	fmt.Printf("build under test: %s\n  %s\n  reports: %s / commit %s / %s\n",
		build.CLI, build.Provenance, info.BinaryVersion, info.Commit, info.Go)
	cli = build.CLI
	repoRoot = root
	checkout = build.Checkout
	return nil
}
