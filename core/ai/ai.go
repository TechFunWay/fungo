// Package ai 是 OpenAI 兼容的文本/视觉模型客户端：一次请求、可带图片、
// 返回文本与用量，不绑定任何厂商 SDK，也不把密钥写进日志。
//
// 适用场景：票据/处方 OCR 后的文本整理、截图识别、批量分类与摘要。
// 应用自己决定配置来源（sysconfig / businessconfig / 环境变量），本包只负责
// 把请求发出去并把结果解出来：
//
//	client, err := ai.New(ai.Config{BaseURL: "https://api.deepseek.com/v1",
//	    APIKey: key, Model: "deepseek-chat"})
//	reply, err := client.Chat(ctx, []ai.Message{{Role: "user", Content: "你好"}}, ai.Options{})
//
//	client, err := ai.New(ai.Config{BaseURL: "https://api.openai.com/v1",
//	    APIKey: key, Model: "gpt-4o-mini"})
//	text, err := client.ExtractText(ctx, "把图片里的文字原样输出", ai.Image{Data: png, MIME: "image/png"})
//
// 约定：BaseURL 是到 /v1 这一层（末尾斜杠会被去掉），请求路径固定追加
// /chat/completions；鉴权用 Bearer。失败会做两次短退避重试（429/5xx），
// 4xx 直接返回，错误消息里带状态码与厂商返回的 message，但不含密钥。
package ai

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

const (
	defaultTimeout = 60 * time.Second
	maxResponse    = 2 << 20 // 2 MiB
	maxImages      = 8
	maxImageBytes  = 10 << 20 // 单图 10 MiB
)

// Config 是客户端配置。
type Config struct {
	BaseURL string
	APIKey  string
	Model   string
	// Timeout 是单次请求超时，默认 60 秒。
	Timeout time.Duration
}

// Complete 判断三项必填是否齐全。
func (c Config) Complete() bool {
	return strings.TrimSpace(c.BaseURL) != "" && strings.TrimSpace(c.APIKey) != "" && strings.TrimSpace(c.Model) != ""
}

// Client 是并发安全的客户端（内部只有一个 *http.Client）。
type Client struct {
	cfg  Config
	http *http.Client
}

// New 校验配置并创建客户端。
func New(cfg Config) (*Client, error) {
	cfg.BaseURL = strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	cfg.APIKey = strings.TrimSpace(cfg.APIKey)
	cfg.Model = strings.TrimSpace(cfg.Model)
	if !cfg.Complete() {
		return nil, errors.New("AI 配置不完整：BaseURL、APIKey、Model 都必填")
	}
	if !strings.HasPrefix(cfg.BaseURL, "http://") && !strings.HasPrefix(cfg.BaseURL, "https://") {
		return nil, errors.New("AI BaseURL 必须以 http:// 或 https:// 开头")
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = defaultTimeout
	}
	return &Client{cfg: cfg, http: &http.Client{Timeout: cfg.Timeout}}, nil
}

// Message 是一条对话消息。带 Images 时按多模态内容发送。
type Message struct {
	Role    string
	Content string
	Images  []Image
}

// Image 是一张图片：Data（字节，推荐）或 URL 二选一。
type Image struct {
	Data []byte
	MIME string
	URL  string
}

// Options 是单次请求的可选参数。
type Options struct {
	Temperature *float64
	MaxTokens   int
	// JSONMode 要求厂商返回 JSON 对象（OpenAI 系 response_format）。
	JSONMode bool
}

// Usage 是厂商返回的 token 用量。
type Usage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

// Reply 是一次调用的结果。
type Reply struct {
	Text  string
	Usage Usage
}

// Chat 发一次对话请求，返回第一条回复文本。
func (c *Client) Chat(ctx context.Context, messages []Message, opts Options) (Reply, error) {
	if len(messages) == 0 {
		return Reply{}, errors.New("至少需要一条消息")
	}
	for _, message := range messages {
		if err := ValidateImages(message.Images); err != nil {
			return Reply{}, err
		}
	}
	payload := map[string]interface{}{
		"model":    c.cfg.Model,
		"messages": buildMessages(messages),
	}
	if opts.Temperature != nil {
		payload["temperature"] = *opts.Temperature
	}
	if opts.MaxTokens > 0 {
		payload["max_tokens"] = opts.MaxTokens
	}
	if opts.JSONMode {
		payload["response_format"] = map[string]string{"type": "json_object"}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return Reply{}, fmt.Errorf("AI 请求序列化失败: %w", err)
	}

	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return Reply{}, ctx.Err()
			case <-time.After(time.Duration(attempt) * time.Second):
			}
		}
		reply, retry, err := c.once(ctx, body)
		if err == nil {
			return reply, nil
		}
		lastErr = err
		if !retry {
			break
		}
	}
	return Reply{}, lastErr
}

// Vision 是「一段提示 + 若干图片」的便捷入口。
func (c *Client) Vision(ctx context.Context, prompt string, images []Image, opts Options) (Reply, error) {
	return c.Chat(ctx, []Message{{Role: "user", Content: prompt, Images: images}}, opts)
}

// ExtractText 让视觉模型把图片里的文字读出来（OCR 的模型兜底）。
func (c *Client) ExtractText(ctx context.Context, prompt string, image Image) (string, error) {
	if strings.TrimSpace(prompt) == "" {
		prompt = "把图片里的文字原样输出，不要解释，不要遗漏。"
	}
	reply, err := c.Vision(ctx, prompt, []Image{image}, Options{})
	if err != nil {
		return "", err
	}
	return reply.Text, nil
}

func (c *Client) once(ctx context.Context, body []byte) (Reply, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.BaseURL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return Reply{}, false, fmt.Errorf("AI 请求创建失败: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.cfg.APIKey)

	resp, err := c.http.Do(req)
	if err != nil {
		retry := true
		var netErr net.Error
		if errors.As(err, &netErr) && netErr.Timeout() {
			retry = false
		}
		if ctx.Err() != nil {
			retry = false
		}
		return Reply{}, retry, fmt.Errorf("AI 服务连接失败: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse))
	if err != nil {
		return Reply{}, true, fmt.Errorf("AI 响应读取失败: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		message := providerError(raw)
		retry := resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500
		return Reply{}, retry, fmt.Errorf("AI 服务返回 %d：%s", resp.StatusCode, message)
	}
	var out struct {
		Choices []struct {
			Message struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Usage Usage `json:"usage"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return Reply{}, false, fmt.Errorf("AI 响应不是合法 JSON: %w", err)
	}
	if len(out.Choices) == 0 {
		return Reply{}, false, errors.New("AI 没有返回任何结果")
	}
	text, err := contentText(out.Choices[0].Message.Content)
	if err != nil {
		return Reply{}, false, err
	}
	return Reply{Text: text, Usage: out.Usage}, false, nil
}

// buildMessages 把统一消息结构翻成 OpenAI 的 content 形状（纯文本用字符串，
// 带图片用 text/image_url 片段数组）。
func buildMessages(messages []Message) []map[string]interface{} {
	out := make([]map[string]interface{}, 0, len(messages))
	for _, message := range messages {
		role := strings.TrimSpace(message.Role)
		if role == "" {
			role = "user"
		}
		if len(message.Images) == 0 {
			out = append(out, map[string]interface{}{"role": role, "content": message.Content})
			continue
		}
		parts := make([]map[string]interface{}, 0, len(message.Images)+1)
		if strings.TrimSpace(message.Content) != "" {
			parts = append(parts, map[string]interface{}{"type": "text", "text": message.Content})
		}
		for _, image := range message.Images {
			if url := imageURL(image); url != "" {
				parts = append(parts, map[string]interface{}{
					"type":      "image_url",
					"image_url": map[string]string{"url": url},
				})
			}
		}
		out = append(out, map[string]interface{}{"role": role, "content": parts})
	}
	return out
}

func imageURL(image Image) string {
	if strings.TrimSpace(image.URL) != "" {
		return strings.TrimSpace(image.URL)
	}
	if len(image.Data) == 0 || len(image.Data) > maxImageBytes {
		return ""
	}
	mime := strings.TrimSpace(image.MIME)
	if mime == "" {
		mime = "image/jpeg"
	}
	return "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(image.Data)
}

// contentText 兼容两种返回：纯字符串，或 [{type:text,text:...}] 片段数组。
func contentText(raw json.RawMessage) (string, error) {
	if len(raw) == 0 {
		return "", errors.New("AI 返回内容为空")
	}
	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		return text, nil
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &parts); err != nil {
		return "", errors.New("AI 返回内容格式无法识别")
	}
	var builder strings.Builder
	for _, part := range parts {
		if part.Type == "text" || part.Type == "" {
			builder.WriteString(part.Text)
		}
	}
	return builder.String(), nil
}

// providerError 从厂商错误体里取 message；取不到就用截断后的原文。
func providerError(raw []byte) string {
	var out struct {
		Error struct {
			Message string `json:"message"`
			Type    string `json:"type"`
		} `json:"error"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(raw, &out); err == nil {
		if out.Error.Message != "" {
			return truncate(out.Error.Message)
		}
		if out.Message != "" {
			return truncate(out.Message)
		}
	}
	return truncate(strings.TrimSpace(string(raw)))
}

func truncate(text string) string {
	runes := []rune(text)
	if len(runes) > 300 {
		runes = runes[:300]
	}
	return string(runes)
}

// ValidateImages 提前校验图片数量与大小，避免把超限请求发到厂商。
func ValidateImages(images []Image) error {
	if len(images) > maxImages {
		return fmt.Errorf("一次最多 %d 张图片", maxImages)
	}
	for index, image := range images {
		if strings.TrimSpace(image.URL) == "" && len(image.Data) == 0 {
			return fmt.Errorf("第 %d 张图片没有内容", index+1)
		}
		if len(image.Data) > maxImageBytes {
			return fmt.Errorf("第 %d 张图片超过 %d MiB", index+1, maxImageBytes>>20)
		}
	}
	return nil
}
