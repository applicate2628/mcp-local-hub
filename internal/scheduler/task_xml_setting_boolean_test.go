package scheduler

import "testing"

func TestTaskSettingBooleanEquivalentRejectsUnsupportedInputs(t *testing.T) {
	for _, tc := range []struct {
		name, element, actual, expected string
	}{
		{"unknown", "Unknown", "false", "false"},
		{"non-boolean", "Priority", "7", "7"},
		{"nested-idle-default", "IdleSettings/StopOnIdleEnd", "", "true"},
		{"equal-invalid", "RunOnlyIfIdle", "FALSE", "FALSE"},
		{"invalid-actual", "RunOnlyIfIdle", "off", "false"},
		{"invalid-expected", "RunOnlyIfIdle", "false", "off"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if TaskSettingBooleanEquivalent(tc.element, tc.actual, tc.expected) {
				t.Fatal("unsupported boolean comparison was accepted")
			}
		})
	}
}
