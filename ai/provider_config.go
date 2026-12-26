package ai

import "message-consolidator/config"

func ProviderConfigFromConfig(cfg *config.Config) ProviderConfig {
	return ProviderConfig{
		DeepSeekAPIKey:           cfg.DeepSeekAPIKey,
		DeepSeekBaseURL:          cfg.DeepSeekBaseURL,
		DeepSeekFilterModel:      cfg.DeepSeekFilterModel,
		DeepSeekAnalysisModel:    cfg.DeepSeekAnalysisModel,
		DeepSeekTranslationModel: cfg.DeepSeekTranslationModel,
		DeepSeekReportModel:      cfg.DeepSeekReportModel,
	}
}
