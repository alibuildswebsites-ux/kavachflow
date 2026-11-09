package credentials

import "testing"

func TestVaultStoresOnlyEncryptedValues(t *testing.T) {
	vault, err := NewVault([]byte("01234567890123456789012345678901"))
	if err != nil {
		t.Fatal(err)
	}
	ref, err := vault.Put("gemini-prod", []byte("secret-value"))
	if err != nil {
		t.Fatal(err)
	}
	if string(vault.values[ref.ID]) == "secret-value" {
		t.Fatal("plaintext was stored")
	}
	value, err := vault.Get(ref)
	if err != nil || string(value) != "secret-value" {
		t.Fatalf("value=%q err=%v", value, err)
	}
}
