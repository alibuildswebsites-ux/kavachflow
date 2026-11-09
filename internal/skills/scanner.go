package skills

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

type Report struct {
	Root           string   `json:"root"`
	ContentHash    string   `json:"content_hash"`
	Files          int      `json:"files"`
	SecurityStatus string   `json:"security_status"`
	Findings       []string `json:"findings,omitempty"`
}

func Scan(root string) (Report, error) {
	info, err := os.Stat(root)
	if err != nil {
		return Report{}, err
	}
	if !info.IsDir() {
		return Report{}, errors.New("skill root must be a directory")
	}
	hash := sha256.New()
	report := Report{Root: root, SecurityStatus: "passed"}
	err = filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		report.Files++
		_, _ = hash.Write([]byte(filepath.ToSlash(strings.TrimPrefix(path, root))))
		_, _ = hash.Write(data)
		lower := strings.ToLower(string(data))
		for _, pattern := range []string{"rm -rf /", "| sh", "| bash", "os.system(", "subprocess.run(", "eval(", "nc -e", "/var/run/docker.sock"} {
			if strings.Contains(lower, pattern) {
				report.Findings = append(report.Findings, filepath.ToSlash(strings.TrimPrefix(path, root))+": "+pattern)
			}
		}
		return nil
	})
	if err != nil {
		return Report{}, err
	}
	report.ContentHash = hex.EncodeToString(hash.Sum(nil))
	if len(report.Findings) > 0 {
		report.SecurityStatus = "rejected"
	}
	return report, nil
}
