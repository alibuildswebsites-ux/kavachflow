package auth

import "testing"

const testScryptHash = "scrypt$16384$8$1$Fyk_tmVOn-GAQhmb2cxpoA$7NIfIlmEDLvX7Fd0_UESVZHCLx7amhPiAchIbTfDWEA"

func TestValidatePasswordHashRejectsMalformedAndExpensiveParameters(t *testing.T) {
	for _, value := range []string{"", "plain-text", "scrypt$1048576$8$1$abc$def", "scrypt$16384$9$1$abc$def"} {
		if ValidatePasswordHash(value) == nil {
			t.Fatalf("invalid password hash accepted: %q", value)
		}
	}
}

func TestVerifyPasswordHash(t *testing.T) {
	if !VerifyPasswordHash(testScryptHash, "unit-test-password") {
		t.Fatal("correct password did not verify")
	}
	if VerifyPasswordHash(testScryptHash, "wrong-password") {
		t.Fatal("incorrect password verified")
	}
	if VerifyPasswordHash("invalid", "unit-test-password") {
		t.Fatal("malformed hash verified")
	}
}
