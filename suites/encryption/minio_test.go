package encryption_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/http"
	"os/exec"
	"strings"
	"testing"
	"time"
)

const minioImage = "cgr.dev/chainguard/minio@sha256:4cf4831a2bbcf13ddca09c1cbcc9faff716dd3c4247e0babc32864b8ee8e0034"

type minio struct {
	container string
	endpoint  string
	bucket    string
	user      string
	password  string
}

func docker(timeout time.Duration, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func randomHex(t *testing.T, n int) string {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatalf("reading random bytes: %v", err)
	}
	return hex.EncodeToString(b)
}

func startMinIO(t *testing.T, bucket string) *minio {
	t.Helper()
	if _, err := docker(30*time.Second, "image", "inspect", minioImage); err != nil {
		if out, err := docker(10*time.Minute, "pull", "--quiet", minioImage); err != nil {
			t.Fatalf("%s is not on this daemon and could not be pulled: %v\n%s", minioImage, err, out)
		}
	}
	m := &minio{bucket: bucket, user: "canary" + randomHex(t, 8), password: randomHex(t, 24)}
	name := fmt.Sprintf("retnd-tests-minio-%d", time.Now().UnixNano())
	id, err := docker(2*time.Minute, "run", "-d", "--name", name,
		"--label", "retnd-tests.suite=encryption",
		"-p", "127.0.0.1::9000",
		"-e", "MINIO_ROOT_USER="+m.user, "-e", "MINIO_ROOT_PASSWORD="+m.password,
		minioImage, "server", "/data")
	if err != nil {
		t.Fatalf("docker run: %v\n%s", err, id)
	}
	m.container = id
	t.Cleanup(func() { _, _ = docker(time.Minute, "rm", "-f", id) })

	port, err := docker(30*time.Second, "port", id, "9000/tcp")
	if err != nil {
		t.Fatalf("docker port: %v\n%s", err, port)
	}
	first := strings.Fields(strings.Split(port, "\n")[0])[0]
	m.endpoint = "http://127.0.0.1:" + first[strings.LastIndex(first, ":")+1:]

	deadline := time.Now().Add(60 * time.Second)
	for {
		resp, err := http.Get(m.endpoint + "/minio/health/ready")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("the S3 server at %s was not ready after 60s", m.endpoint)
		}
		time.Sleep(250 * time.Millisecond)
	}
	if out, err := docker(30*time.Second, "exec", id, "mkdir", "-p", "/data/"+bucket); err != nil {
		t.Fatalf("creating bucket %s: %v\n%s", bucket, err, out)
	}
	return m
}

func (m *minio) pause(t *testing.T) {
	t.Helper()
	if out, err := docker(30*time.Second, "pause", m.container); err != nil {
		t.Fatalf("docker pause: %v\n%s", err, out)
	}
}

func (m *minio) unpause(t *testing.T) {
	t.Helper()
	if out, err := docker(30*time.Second, "unpause", m.container); err != nil {
		t.Fatalf("docker unpause: %v\n%s", err, out)
	}
}
