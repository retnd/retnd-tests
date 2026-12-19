package encryption_test

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"testing"

	"github.com/retnd/retnd-tests/tools/getbuild"
)

var (
	build    getbuild.Build
	repoRoot string
)

func TestMain(m *testing.M) {
	flag.Parse()
	code, err := setup()
	if err != nil {
		fmt.Fprintln(os.Stderr, "encryption suite setup:", err)
		os.Exit(1)
	}
	if code != 0 {
		os.Exit(code)
	}
	os.Exit(m.Run())
}

func setup() (int, error) {
	root, err := getbuild.RepoRoot(".")
	if err != nil {
		return 1, err
	}
	repoRoot = root
	pin, err := getbuild.LoadPin(root)
	if err != nil {
		return 1, err
	}
	build, err = getbuild.Resolve(root, pin)
	if err != nil {
		return 1, err
	}
	info, err := getbuild.Handshake(build)
	if err != nil {
		return 1, err
	}
	fmt.Printf("build under test: %s\n  %s\n  reports: %s / commit %s / rclone %s / %s\n",
		build.CLI, build.Provenance, info.BinaryVersion, info.Commit, info.Rclone, info.Go)
	if out, err := exec.Command("docker", "info", "--format", "{{.ServerVersion}}").CombinedOutput(); err != nil {
		return 1, fmt.Errorf("this suite needs a docker daemon for its two S3 servers and a missing one is a failure, not a skip: %v: %s", err, out)
	}
	return 0, nil
}
