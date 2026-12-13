package ai

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestChatSendsOpenAIRequest(t *testing.T) {
	var seen struct {
		path   string
		auth   string
		body   map[string]interface{}
		method string
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen.path = r.URL.Path
		seen.auth = r.Header.Get("Authorization")
		seen.method = r.Method
		_ = json.NewDecoder(r.Body).Decode(&seen.body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"你好"}}],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}`))
	}))
	defer server.Close()

	client, err := New(Config{BaseURL: server.URL + "/v1/", APIKey: "secret-key", Model: "test-model"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	temp := 0.2
	reply, err := client.Chat(context.Background(), []Message{{Role: "user", Content: "hi"}}, Options{Temperature: &temp, MaxTokens: 64, JSONMode: true})
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if reply.Text != "你好" || reply.Usage.TotalTokens != 5 {
		t.Fatalf("reply = %+v", reply)
	}
	if seen.path != "/v1/chat/completions" || seen.method != http.MethodPost {
		t.Fatalf("seen = %+v", seen)
	}
	if seen.auth != "Bearer secret-key" {
		t.Fatalf("auth = %q", seen.auth)
	}
	if seen.body["model"] != "test-model" || seen.body["max_tokens"].(float64) != 64 || seen.body["temperature"].(float64) != 0.2 {
		t.Fatalf("body = %+v", seen.body)
	}
	if _, ok := seen.body["response_format"]; !ok {
		t.Fatalf("json mode missing: %+v", seen.body)
	}
}

func TestVisionSendsDataURL(t *testing.T) {
	var content []map[string]interface{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct {
				Content []map[string]interface{} `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		content = body.Messages[0].Content
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":[{"type":"text","text":"识别结果"}]}}]}`))
	}))
	defer server.Close()

	client, err := New(Config{BaseURL: server.URL, APIKey: "k", Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	png := []byte{0x89, 'P', 'N', 'G'}
	text, err := client.ExtractText(context.Background(), "读出文字", Image{Data: png, MIME: "image/png"})
	if err != nil || text != "识别结果" {
		t.Fatalf("ExtractText = %q %v", text, err)
	}
	if len(content) != 2 || content[0]["type"] != "text" || content[1]["type"] != "image_url" {
		t.Fatalf("content = %+v", content)
	}
	url := content[1]["image_url"].(map[string]interface{})["url"].(string)
	want := "data:image/png;base64," + base64.StdEncoding.EncodeToString(png)
	if url != want {
		t.Fatalf("image url = %q", url)
	}
}

func TestProviderErrorAndRetry(t *testing.T) {
	attempts := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		if attempts == 1 {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"error":{"message":"upstream boom"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
	}))
	defer server.Close()
	client, err := New(Config{BaseURL: server.URL, APIKey: "k", Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	reply, err := client.Chat(context.Background(), []Message{{Role: "user", Content: "x"}}, Options{})
	if err != nil || reply.Text != "ok" || attempts != 2 {
		t.Fatalf("retry = %+v %v attempts=%d", reply, err, attempts)
	}

	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"message":"bad key"}}`))
	}))
	defer bad.Close()
	client, _ = New(Config{BaseURL: bad.URL, APIKey: "k", Model: "m"})
	if _, err := client.Chat(context.Background(), []Message{{Role: "user", Content: "x"}}, Options{}); err == nil || !strings.Contains(err.Error(), "400") || !strings.Contains(err.Error(), "bad key") {
		t.Fatalf("4xx error = %v", err)
	}
}

func TestNewValidationAndImageLimits(t *testing.T) {
	for _, cfg := range []Config{
		{},
		{BaseURL: "https://x", APIKey: "", Model: "m"},
		{BaseURL: "ftp://x", APIKey: "k", Model: "m"},
	} {
		if _, err := New(cfg); err == nil {
			t.Fatalf("config %+v should fail", cfg)
		}
	}
	if err := ValidateImages([]Image{{}}); err == nil {
		t.Fatal("empty image should fail")
	}
	tooMany := make([]Image, maxImages+1)
	for i := range tooMany {
		tooMany[i] = Image{Data: []byte{1}}
	}
	if err := ValidateImages(tooMany); err == nil {
		t.Fatal("too many images should fail")
	}
	if err := ValidateImages([]Image{{URL: "https://example.com/a.png"}}); err != nil {
		t.Fatalf("url image = %v", err)
	}
}

func TestTimeoutUsesContext(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(200 * time.Millisecond)
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"late"}}]}`))
	}))
	defer server.Close()
	client, _ := New(Config{BaseURL: server.URL, APIKey: "k", Model: "m", Timeout: 50 * time.Millisecond})
	ctx := context.Background()
	if _, err := client.Chat(ctx, []Message{{Role: "user", Content: "x"}}, Options{}); err == nil {
		t.Fatal("timeout should fail")
	}
}
