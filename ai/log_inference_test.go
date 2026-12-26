package ai

import (
	"context"
	"testing"
	"time"

	"message-consolidator/internal/lifecycle"
	"message-consolidator/internal/testutil"
	"message-consolidator/store"
)

func countInferenceLogs(t *testing.T, source string) int {
	t.Helper()
	var n int
	if err := store.GetDB().QueryRow("SELECT COUNT(*) FROM ai_inference_logs WHERE source = ?", source).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestLogInferenceAsync_IsOwnedAndSurvivesClosedAdmission(t *testing.T) {
	cleanup, err := testutil.SetupTestDB(store.InitDB, store.ResetForTest)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	owner := lifecycle.New(context.Background())
	defer lifecycle.Install(lifecycle.Install(lifecycle.Jobs{Interruptible: owner, Drained: owner}))
	client := &AIClient{}

	client.logInferenceAsync("before-close", "in", "out")
	owner.Close()
	select {
	case <-owner.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("inference log was not joined")
	}
	if countInferenceLogs(t, "before-close") != 1 {
		t.Error("accepted log missing after join")
	}

	client.logInferenceAsync("after-close", "in", "out")
	if countInferenceLogs(t, "after-close") != 1 {
		t.Error("log dropped once admission closed")
	}
}
