package scanner

import (
	"errors"
	"testing"

	"message-consolidator/ai"
	"message-consolidator/config"
)

func TestInitContinuesWithoutAIClient(t *testing.T) {
	oldCfg, oldDeps := cfg, deps
	t.Cleanup(func() { cfg, deps = oldCfg, oldDeps })
	deps = scanDeps{}

	initWithAIClient(&config.Config{DeepSeekAPIKey: "test", SlackToken: "test"}, func(ai.ProviderConfig) (*ai.AIClient, error) {
		return nil, errors.New("client unavailable")
	})

	if deps.gClient != nil || deps.tasksSvc != nil || deps.completionSvc != nil || deps.filterSvc != nil {
		t.Error("AI-dependent services must remain disabled")
	}
	if deps.roomLockSvc == nil || deps.slackClient == nil || deps.reminderSvc == nil || deps.exclusionSvc == nil || deps.pastEventSvc == nil {
		t.Error("non-AI services must be initialized when AI client creation fails")
	}
}

func TestInitAIConfigurationPaths(t *testing.T) {
	oldCfg, oldDeps := cfg, deps
	t.Cleanup(func() { cfg, deps = oldCfg, oldDeps })
	deps = scanDeps{}
	called := false
	factory := func(ai.ProviderConfig) (*ai.AIClient, error) {
		called = true
		return &ai.AIClient{}, nil
	}

	initWithAIClient(&config.Config{}, factory)
	if called || deps.gClient != nil || deps.exclusionSvc == nil || deps.pastEventSvc == nil {
		t.Fatal("AI should be skipped and non-AI services initialized when unconfigured")
	}

	initWithAIClient(&config.Config{DeepSeekAPIKey: "test"}, factory)
	if !called || deps.gClient == nil || deps.tasksSvc == nil || deps.completionSvc == nil || deps.filterSvc == nil {
		t.Fatal("AI-dependent services should be initialized when the client succeeds")
	}

	initWithAIClient(&config.Config{DeepSeekAPIKey: "test"}, func(ai.ProviderConfig) (*ai.AIClient, error) {
		return nil, errors.New("client unavailable")
	})
	if deps.gClient != nil || deps.tasksSvc != nil || deps.completionSvc != nil || deps.filterSvc != nil {
		t.Error("failed reinitialization must disable previous AI-dependent services")
	}
}
