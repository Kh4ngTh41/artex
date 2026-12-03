package db

import (
	"errors"
	"fmt"
	"testing"
	"time"
)

// The advisor binding (migration 0030) round-trips through SetAgentAdvisorProfile,
// stays independent of the main binding, and is nulled when the profile is deleted.
func TestAgentAdvisorProfileSetUnsetAndDelete(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v) - skipping", err)
	}
	// Registered FIRST so it runs LAST, after the row cleanup below.
	t.Cleanup(func() { d.Close() })

	suffix := time.Now().UnixNano()
	profileID, err := d.SaveProfile(&LLMProfile{
		Name: fmt.Sprintf("advisor-profile-%d", suffix), Format: "anthropic", Model: "advisor-model", APIKey: "test-key",
	})
	if err != nil {
		t.Fatal(err)
	}
	ag, err := d.CreateAgent(fmt.Sprintf("advisor_agent_%d", suffix), "advisor agent", "")
	if err != nil {
		_ = d.DeleteProfile(profileID)
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanupErr(t, "agent", d.DeleteAgent(ag.Key))
		_ = d.DeleteProfile(profileID) // normally already deleted below
	})
	if ag.AdvisorLLMProfileID != nil {
		t.Fatalf("new agent has an advisor: %v", *ag.AdvisorLLMProfileID)
	}

	if err := d.SetAgentAdvisorProfile(ag.Key, &profileID); err != nil {
		t.Fatal(err)
	}
	got, err := d.GetAgentByKey(ag.Key)
	if err != nil {
		t.Fatal(err)
	}
	if got.AdvisorLLMProfileID == nil || *got.AdvisorLLMProfileID != profileID {
		t.Fatalf("advisor = %v, want %d", got.AdvisorLLMProfileID, profileID)
	}
	if got.LLMProfileID != nil {
		t.Fatalf("advisor binding leaked into the main binding: %v", *got.LLMProfileID)
	}

	if err := d.SetAgentAdvisorProfile(ag.Key, nil); err != nil {
		t.Fatal(err)
	}
	if got, _ = d.GetAgentByKey(ag.Key); got.AdvisorLLMProfileID != nil {
		t.Fatalf("advisor not cleared: %v", *got.AdvisorLLMProfileID)
	}

	missing := profileID + 1_000_000
	if err := d.SetAgentAdvisorProfile(ag.Key, &missing); !errors.Is(err, ErrLLMProfileNotFound) {
		t.Fatalf("binding a missing profile: err = %v, want ErrLLMProfileNotFound", err)
	}

	if err := d.SetAgentAdvisorProfile(ag.Key, &profileID); err != nil {
		t.Fatal(err)
	}
	if err := d.DeleteProfile(profileID); err != nil {
		t.Fatalf("delete advisor profile: %v", err)
	}
	if got, _ = d.GetAgentByKey(ag.Key); got.AdvisorLLMProfileID != nil {
		t.Fatalf("advisor survived profile deletion: %v", *got.AdvisorLLMProfileID)
	}
}
