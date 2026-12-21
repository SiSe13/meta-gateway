package proxy

import (
	"net/http"
	"strings"

	"github.com/lan/balbo/internal/adapters"
	"github.com/lan/balbo/internal/domain"
)

type protocolPlan struct {
	adapter            adapters.ForwardAdapter
	upstreamProtocol   string
	translation        *adapters.Translation
	anthropic          bool
	responses          bool
	nativeFallback     bool
	translateResponses bool
	unsupported        bool
}

// Protocol selection is independent of retries, billing and request mutation.
// OpenAI 兼容渠道默认先走原生 Responses，显式指定 Chat 时跳过原生请求。
func (s *Service) planProtocol(adapter adapters.ForwardAdapter, req Request, prompt, upstreamProtocol string) protocolPlan {
	protocol := strings.ToLower(strings.TrimSpace(req.DownstreamProtocol))
	plan := protocolPlan{adapter: adapter, anthropic: protocol == "anthropic", responses: protocol == "responses" && req.OpenAIPath == "responses"}
	if req.Method == http.MethodPost && upstreamProtocol != domain.UpstreamProtocolAuto &&
		(req.OpenAIPath == "chat/completions" || req.OpenAIPath == "messages" || req.OpenAIPath == "responses") {
		switch req.OpenAIPath {
		case "chat/completions":
			protocol = "openai"
		case "messages":
			protocol, plan.anthropic = "anthropic", true
		case "responses":
			protocol, plan.responses = "responses", true
		}
		target := ""
		switch upstreamProtocol {
		case domain.UpstreamProtocolResponses:
			target = "responses"
			plan.adapter = adapters.OpenAIPassthroughAdapter{}
		case domain.UpstreamProtocolChat:
			target = "openai"
			plan.adapter = adapters.OpenAIPassthroughAdapter{}
		case domain.UpstreamProtocolMessages:
			target = "anthropic"
			plan.adapter = adapters.AnthropicForwardAdapter{}
		default:
			return plan
		}
		switch target {
		case "openai":
			plan.upstreamProtocol = "chat"
		case "anthropic":
			plan.upstreamProtocol = "messages"
		default:
			plan.upstreamProtocol = target
		}
		// 同协议不包装，保留原生请求头、响应映射及流式处理。显式 Responses 不自动回退。
		if protocol == target {
			return plan
		}
		registry := s.registry
		if registry == nil || registry.Translations == nil {
			plan.unsupported = true
			return plan
		}
		// 显式指定 Messages 时，Responses 客户端和 Messages 客户端并不共用同一条
		// 翻译：前者直转 Anthropic，后者若上游是 OpenAI 兼容渠道则反向转 Chat。
		// 只有 Responses→Messages 是显式协议配置下的直转路径，其余沿用原矩阵。
		translation, ok := registry.Translations.Lookup(protocol, target)
		plan.unsupported = !ok || translation.Body == nil || translation.Response == nil ||
			(req.Stream && translation.Stream == nil)
		plan.translation = &translation
		plan.translateResponses = plan.responses
		return plan
	}
	family := adapters.CanonicalFamily(adapter.Name())
	if plan.responses {
		// 自动模式保持既有渠道能力边界。
		plan.unsupported = family != "openai"
		if !plan.unsupported && s.registry != nil && s.registry.Translations != nil {
			if translation, ok := s.registry.Translations.Lookup("responses", "openai"); ok && translation.Body != nil && translation.Response != nil {
				plan.nativeFallback = true
			}
		}
		return plan
	}
	if !plan.anthropic || req.OpenAIPath != "messages" || adapter.Name() == "anthropic" {
		return plan
	}
	if s.registry != nil && s.registry.Translations != nil {
		if translation, ok := s.registry.Translations.Lookup(protocol, family); ok && translation.Body != nil {
			plan.translation = &translation
			return plan
		}
	}
	plan.adapter = adapters.ComposeDownstream(adapter, protocol)
	if composed, ok := plan.adapter.(*adapters.ComposeForwardAdapter); ok {
		prompt = strings.TrimSpace(prompt)
		composed.OnOpenAI = func(body []byte) ([]byte, error) {
			if prompt != "" {
				return injectSystemPrompt(body, prompt), nil
			}
			return body, nil
		}
	}
	return plan
}
