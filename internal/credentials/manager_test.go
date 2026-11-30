package credentials

import (
	"strings"
	"testing"
)

func TestManagerMasksAndDeletesSecrets(t *testing.T) {
	m, err := NewManager([]byte("01234567890123456789012345678901"))
	if err != nil {
		t.Fatal(err)
	}
	key, err := m.Add("google-ai-studio", "primary", "AIza-secret-value-1234")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(key.Masked, "secret-value") || key.Masked == "AIza-secret-value-1234" {
		t.Fatalf("secret was not masked: %q", key.Masked)
	}
	value, found, err := m.GetSecret(key.ID)
	if err != nil || !found || string(value) != "AIza-secret-value-1234" {
		t.Fatalf("stored secret=%q found=%v err=%v", value, found, err)
	}
	if !m.Delete(key.ID) || m.Delete(key.ID) {
		t.Fatal("delete lifecycle is incorrect")
	}
	if _, found, err := m.GetSecret(key.ID); err != nil || found {
		t.Fatalf("deleted secret found=%v err=%v", found, err)
	}
}
