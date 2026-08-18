package auth

import "testing"

func TestHashAndVerify(t *testing.T) {
	hash, err := Hash("correct horse battery staple")
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	if !Verify(hash, "correct horse battery staple") {
		t.Fatal("the correct password did not verify")
	}
	if Verify(hash, "wrong password") {
		t.Fatal("a wrong password verified")
	}
}

func TestHashIsSalted(t *testing.T) {
	a, _ := Hash("same")
	b, _ := Hash("same")
	if a == b {
		t.Fatal("two hashes of the same password are identical; salt is not being used")
	}
}

func TestEmptyPasswordRejected(t *testing.T) {
	if _, err := Hash(""); err == nil {
		t.Fatal("expected an empty password to be rejected")
	}
}

func TestMalformedHashNeverVerifies(t *testing.T) {
	for _, bad := range []string{
		"",
		"plaintext",
		"pbkdf2-sha256$notanumber$c2FsdA$a2V5",
		"pbkdf2-sha256$1000$!!!$a2V5",
		"scrypt$1000$c2FsdA$a2V5",
	} {
		if Verify(bad, "anything") {
			t.Errorf("malformed hash %q verified", bad)
		}
	}
}
