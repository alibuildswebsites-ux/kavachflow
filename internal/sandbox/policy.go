package sandbox

import (
	"errors"
	"fmt"
)

type Policy struct {
	NetworkEnabled      bool
	ReadOnlyRoot        bool
	NoNewPrivileges     bool
	DropAllCapabilities bool
	MemoryLimitMB       int64
	CPULimitMilli       int64
	ProcessLimit        int
}

func DefaultPolicy() Policy {
	return Policy{ReadOnlyRoot: true, NoNewPrivileges: true, DropAllCapabilities: true, MemoryLimitMB: 512, CPULimitMilli: 1000, ProcessLimit: 128}
}
func (p Policy) Validate() error {
	if p.NetworkEnabled {
		return errors.New("sandbox network must be disabled by default")
	}
	if !p.ReadOnlyRoot {
		return errors.New("sandbox root filesystem must be read-only")
	}
	if !p.NoNewPrivileges {
		return errors.New("sandbox must set no-new-privileges")
	}
	if !p.DropAllCapabilities {
		return errors.New("sandbox must drop all capabilities")
	}
	if p.MemoryLimitMB <= 0 || p.CPULimitMilli <= 0 || p.ProcessLimit <= 0 {
		return errors.New("sandbox resource limits must be positive")
	}
	if p.MemoryLimitMB > 8192 || p.CPULimitMilli > 8000 || p.ProcessLimit > 2048 {
		return errors.New("sandbox resource limits exceed platform maxima")
	}
	return nil
}
func (p Policy) DockerArgs() []string {
	if err := p.Validate(); err != nil {
		return nil
	}
	memory := itoa(p.MemoryLimitMB) + "m"
	return []string{"--read-only", "--network=none", "--security-opt=no-new-privileges:true", "--security-opt=seccomp=builtin", "--cap-drop=ALL", "--memory=" + memory, "--memory-swap=" + memory, "--pids-limit=" + itoa(int64(p.ProcessLimit)), "--cpus=" + fmt.Sprintf("%.3f", float64(p.CPULimitMilli)/1000), "--tmpfs", "/tmp:rw,noexec,nosuid,nodev,size=64m"}
}
func itoa(value int64) string {
	if value == 0 {
		return "0"
	}
	negative := value < 0
	if negative {
		value = -value
	}
	buf := make([]byte, 0, 20)
	for value > 0 {
		buf = append([]byte{byte('0' + value%10)}, buf...)
		value /= 10
	}
	if negative {
		buf = append([]byte{'-'}, buf...)
	}
	return string(buf)
}
