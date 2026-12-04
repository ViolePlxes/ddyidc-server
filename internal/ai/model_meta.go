package ai

// officialModelMeta 是官方公开规格的本地种子；只在 sync 时补齐，管理端手动值优先。
// 只收录能从厂商官方文档确认的 modelId，查不到的留空（前端按“没有就不显示”处理）。
type officialMeta struct {
	Context string
	Output  string
	Source  string
}

var officialModelMeta = map[string]officialMeta{
	// OpenAI
	"gpt-4o":                 {"128K", "16K", "https://platform.openai.com/docs/models/gpt-4o"},
	"gpt-4o-mini":            {"128K", "16K", "https://platform.openai.com/docs/models/gpt-4o-mini"},
	"gpt-4.1":                {"1M", "32K", "https://platform.openai.com/docs/models/gpt-4.1"},
	"gpt-4.1-mini":           {"1M", "32K", "https://platform.openai.com/docs/models/gpt-4.1-mini"},
	"gpt-4-turbo":            {"128K", "4K", "https://platform.openai.com/docs/models/gpt-4-turbo"},
	"o3":                     {"200K", "100K", "https://platform.openai.com/docs/models/o3"},
	"gpt-5":                  {"400K", "128K", "https://platform.openai.com/docs/models/gpt-5"},
	"gpt-5-mini":             {"400K", "128K", "https://platform.openai.com/docs/models/gpt-5-mini"},
	"gpt-5-nano":             {"400K", "128K", "https://platform.openai.com/docs/models/gpt-5-nano"},
	"text-embedding-3-small": {"8191", "", "https://platform.openai.com/docs/models/text-embedding-3-small"},
	"text-embedding-3-large": {"8191", "", "https://platform.openai.com/docs/models/text-embedding-3-large"},
	// Anthropic
	"claude-4.5-sonnet":        {"200K", "64K", "https://docs.anthropic.com/en/docs/about-claude/models"},
	"claude-4.5-haiku":         {"200K", "64K", "https://docs.anthropic.com/en/docs/about-claude/models"},
	"claude-sonnet-4-20250514": {"200K", "64K", "https://docs.anthropic.com/en/docs/about-claude/models"},
	// Google
	"gemini-2.5-pro":        {"1M", "64K", "https://ai.google.dev/gemini-api/docs/models"},
	"gemini-2.5-flash":      {"1M", "64K", "https://ai.google.dev/gemini-api/docs/models"},
	"gemini-2.5-flash-lite": {"1M", "64K", "https://ai.google.dev/gemini-api/docs/models"},
	// 阿里通义
	"qwen-max":  {"32K", "8K", "https://help.aliyun.com/zh/model-studio/models"},
	"qwen-plus": {"128K", "8K", "https://help.aliyun.com/zh/model-studio/models"},
}
