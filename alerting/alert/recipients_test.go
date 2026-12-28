package alert

import (
	"errors"
	"slices"
	"testing"
)

func TestAlert_SendToEachRecipient(t *testing.T) {
	scenarios := []struct {
		name              string
		unreached         []string
		resolved          bool
		failing           []string
		expectedAttempts  []string
		expectedUnreached []string
		expectedError     bool
	}{
		{name: "all-reached", expectedAttempts: []string{"a", "b", "c"}},
		{name: "first-fails", failing: []string{"a"}, expectedAttempts: []string{"a", "b", "c"}, expectedUnreached: []string{"a"}},
		{name: "all-fail", failing: []string{"a", "b", "c"}, expectedAttempts: []string{"a", "b", "c"}, expectedError: true},
		{name: "retry-reaches-everyone", unreached: []string{"b", "c"}, expectedAttempts: []string{"b", "c"}},
		{name: "retry-reaches-some", unreached: []string{"b", "c"}, failing: []string{"b"}, expectedAttempts: []string{"b", "c"}, expectedUnreached: []string{"b"}},
		{name: "retry-reaches-nobody", unreached: []string{"b", "c"}, failing: []string{"b", "c"}, expectedAttempts: []string{"b", "c"}, expectedUnreached: []string{"b", "c"}, expectedError: true},
		{name: "resolved-goes-to-everyone", resolved: true, unreached: []string{"b"}, expectedAttempts: []string{"a", "b", "c"}, expectedUnreached: []string{"b"}},
		{name: "resolved-failure-is-not-stored", resolved: true, failing: []string{"b"}, expectedAttempts: []string{"a", "b", "c"}},
	}
	for _, scenario := range scenarios {
		t.Run(scenario.name, func(t *testing.T) {
			alert := &Alert{Type: TypeVonage, UnreachedRecipients: scenario.unreached}
			var attempts []string
			err := alert.SendToEachRecipient([]string{"a", "b", "c"}, scenario.resolved, func(recipient string) error {
				attempts = append(attempts, recipient)
				if slices.Contains(scenario.failing, recipient) {
					return errors.New("rejected")
				}
				return nil
			})
			if (err != nil) != scenario.expectedError {
				t.Errorf("expected error: %v, got %v", scenario.expectedError, err)
			}
			if !slices.Equal(attempts, scenario.expectedAttempts) {
				t.Errorf("expected attempts %v, got %v", scenario.expectedAttempts, attempts)
			}
			if !slices.Equal(alert.UnreachedRecipients, scenario.expectedUnreached) {
				t.Errorf("expected unreached recipients %v, got %v", scenario.expectedUnreached, alert.UnreachedRecipients)
			}
		})
	}
}
