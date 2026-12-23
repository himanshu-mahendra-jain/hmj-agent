package chat

import "hmj-agent/v2/internal/config"

// EffortLabel says what reasoning effort a request to model over provider asks for. That is
// the configured level, or "default" when none is set and the provider chooses. Where Gemini
// maps max to xhigh and none to low, or Anthropic maps none and minimal to low, the label gives
// the level sent and the one configured. When thinking is off on a protocol that sends effort only with
// reasoning, it says that the level is not sent. A provider whose protocol hmj finds by
// probing is shown as configured.
func EffortLabel(provider config.Provider, model config.Model) string {
	if model.Effort == "" {
		return "default"
	}
	api, source := provider.WireAPISource()
	if source == config.SourceDefault {
		return model.Effort
	}
	switch {
	case api != config.APIAnthropic && !model.ThinkingEnabled():
		return "default (" + model.Effort + " not sent: thinking off)"
	case api == config.APIGemini && geminiThinkingLevel(model.Effort) != model.Effort:
		return geminiThinkingLevel(model.Effort) + " (from " + model.Effort + ")"
	case api == config.APIAnthropic && anthropicEffort(model.Effort) != model.Effort:
		return anthropicEffort(model.Effort) + " (from " + model.Effort + ")"
	}
	return model.Effort
}
