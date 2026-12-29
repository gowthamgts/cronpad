package auth

import (
	"testing"
)

func TestHashAndVerifyPassword(t *testing.T) {
	h1, err := HashPassword("correct horse battery staple")
	if err != nil {
		t.Fatal(err)
	}
	h2, err := HashPassword("correct horse battery staple")
	if err != nil {
		t.Fatal(err)
	}
	if h1 == h2 {
		t.Fatal("expected distinct salts per hash")
	}
	if !VerifyPassword("correct horse battery staple", h1) {
		t.Fatal("expected valid password to verify")
	}
	if VerifyPassword("wrong password", h1) {
		t.Fatal("expected wrong password to fail")
	}
	if VerifyPassword("short", dummyHash) {
		t.Fatal("dummy hash must never match")
	}
	if _, err := HashPassword("short"); err == nil {
		t.Fatal("expected minimum length error")
	}
}
