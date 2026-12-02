package claudecode

import "testing"

func TestSessionUUID(t *testing.T) {
	// Vector computed independently with Python's uuid.uuid5 and the
	// namespace constant.
	if got, want := SessionUUID("worker:abc"), "2a131233-cb74-5ff5-92b5-a57cc02a7d4c"; got != want {
		t.Fatalf("SessionUUID = %s, want %s", got, want)
	}
	if SessionUUID("a") == SessionUUID("b") {
		t.Fatal("distinct keys collide")
	}
	if SessionUUID("a") != SessionUUID("a") {
		t.Fatal("not deterministic")
	}
}
