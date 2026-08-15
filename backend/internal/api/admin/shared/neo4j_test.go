package shared

import (
	"errors"
	"testing"
)

func TestIsMissingDockerNetworkError(t *testing.T) {
	err := errors.New("docker start failed: exit status 1 — Error response from daemon: failed to set up container networking: network 37a91b0f38259ae0e2e5c37f686f9ffcf9ae3c12ddce49f4134057c00d1ab691 not found")
	if !isMissingDockerNetworkError(err) {
		t.Fatal("expected missing docker network error to be detected")
	}

	other := errors.New("docker start failed: exit status 1 — Error response from daemon: driver failed programming external connectivity")
	if isMissingDockerNetworkError(other) {
		t.Fatal("expected unrelated docker start error to be ignored")
	}
}
