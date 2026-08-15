package middleware

import "testing"

func TestDependencyStatusRequiresTwoFailuresToMarkDown(t *testing.T) {
	status := &dependencyStatus{ready: true}

	status.recordCheck(false)
	if !status.isReady() {
		t.Fatal("expected dependency to remain ready after first failed probe")
	}

	status.recordCheck(false)
	if status.isReady() {
		t.Fatal("expected dependency to be marked down after second consecutive failed probe")
	}
}

func TestDependencyStatusSuccessResetsFailureCount(t *testing.T) {
	status := &dependencyStatus{ready: true}

	status.recordCheck(false)
	status.recordCheck(true)
	if !status.isReady() {
		t.Fatal("expected successful probe to keep dependency ready")
	}

	status.recordCheck(false)
	if !status.isReady() {
		t.Fatal("expected failure counter to reset after a successful probe")
	}

	status.recordCheck(false)
	if status.isReady() {
		t.Fatal("expected dependency to be marked down after two new consecutive failures")
	}
}
