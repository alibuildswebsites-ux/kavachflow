package sandbox

import (
	"strings"
	"testing"
)

func TestDefaultPolicyIsSafe(t *testing.T) {
	policy := DefaultPolicy()
	if err := policy.Validate(); err != nil {
		t.Fatal(err)
	}
	args := policy.DockerArgs()
	if len(args) == 0 {
		t.Fatal("no docker policy args")
	}
}
func TestPolicyRejectsNetwork(t *testing.T) {
	policy := DefaultPolicy()
	policy.NetworkEnabled = true
	if err := policy.Validate(); err == nil {
		t.Fatal("network-enabled sandbox accepted")
	}
}

func TestPolicyRejectsUnboundedResourceRequests(t *testing.T) {
	policy := DefaultPolicy()
	policy.MemoryLimitMB = 1 << 20
	if err := policy.Validate(); err == nil {
		t.Fatal("excessive memory limit was accepted")
	}
	args := DefaultPolicy().DockerArgs()
	joined := strings.Join(args, " ")
	for _, required := range []string{"--network=none", "--security-opt=seccomp=builtin", "--memory-swap=512m", "--pids-limit=128", "--tmpfs /tmp:rw,noexec,nosuid,nodev,size=64m"} {
		if !strings.Contains(joined, required) {
			t.Errorf("DockerArgs() missing %q: %v", required, args)
		}
	}
}
