package waga

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestParseWebhookFromMe(t *testing.T) {
	v := NewWebhookVerifier("s")
	payload := []byte(`{"event":"message.from_me","from_me":true,"message_id":"M1","from":"6281200000001@s.whatsapp.net",
		"chat":"6281300000821@s.whatsapp.net","to":"6281300000821@s.whatsapp.net","to_addressing_mode":"pn",
		"type":"text","text":"hi","reply_to":{"id":"Q1","from_me":false,"text":"halo"},
		"media":null}`)
	ev, err := v.ParseWebhook(payload, ComputeSignature(payload, "s"))
	if err != nil {
		t.Fatal(err)
	}
	if ev.Event != WebhookEventMessageFromMe || ev.Incoming != nil || ev.FromMe == nil {
		t.Fatalf("ev = %+v", ev)
	}
	if !ev.FromMe.FromMe || ev.FromMe.To != "6281300000821@s.whatsapp.net" || ev.FromMe.ReplyTo == nil || ev.FromMe.ReplyTo.ID != "Q1" {
		t.Fatalf("payload = %+v", ev.FromMe)
	}
}

func TestParseWebhookIncomingKindsAndMedia(t *testing.T) {
	v := NewWebhookVerifier("s")
	payload := []byte(`{"event":"message.incoming","type":"reaction","reaction":{"emoji":"👍","target_id":"T1","target_from_me":true},
		"media":{"type":"audio","mime_type":"audio/ogg","hosted":false,"error":"too_large"}}`)
	ev, err := v.ParseWebhook(payload, ComputeSignature(payload, "s"))
	if err != nil {
		t.Fatal(err)
	}
	p := ev.Incoming
	if p.Type != IncomingMessageTypeReaction || p.Reaction == nil || !p.Reaction.TargetFromMe || p.Reaction.TargetID != "T1" {
		t.Fatalf("reaction = %+v", p.Reaction)
	}
	if p.Media.Hosted == nil || *p.Media.Hosted || p.Media.Error != "too_large" {
		t.Fatalf("media = %+v", p.Media)
	}
}

func TestVerifySignatureV2(t *testing.T) {
	body := []byte(`{"event":"message.incoming"}`)
	now := time.Unix(1765245600, 0)
	v := NewWebhookVerifier("secret")
	v.now = func() time.Time { return now }
	sig := ComputeSignatureV2(body, "secret", now.Unix())

	if !v.VerifySignatureV2(body, "1765245600", sig, 0) {
		t.Fatal("valid signature rejected")
	}
	if v.VerifySignatureV2(body, "1765245000", ComputeSignatureV2(body, "secret", 1765245000), 0) {
		t.Fatal("stale timestamp (600s) accepted with default tolerance")
	}
	if !v.VerifySignatureV2(body, "1765245000", ComputeSignatureV2(body, "secret", 1765245000), 15*time.Minute) {
		t.Fatal("timestamp within explicit tolerance rejected")
	}
	if v.VerifySignatureV2([]byte(`{"event":"message.sent"}`), "1765245600", sig, 0) {
		t.Fatal("tampered body accepted")
	}
	if v.VerifySignatureV2(body, "1765245601", sig, 0) {
		t.Fatal("tampered timestamp accepted")
	}
	if v.VerifySignatureV2(body, "abc", sig, 0) || v.VerifySignatureV2(body, "1765245600", "deadbeef", 0) {
		t.Fatal("malformed headers accepted")
	}
}

func TestRetryAfterOnRateLimit(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "4")
		w.WriteHeader(http.StatusTooManyRequests)
		w.Write([]byte(`{"code":429,"error":"rate limited; retry after 4s"}`))
	}))
	defer server.Close()
	client := NewClient(WithBaseURL(server.URL+"/api/v1"), WithToken("t"))
	_, err := client.SendText(context.Background(), "628222", "hi")
	var sdkErr *SDKError
	if !errors.As(err, &sdkErr) || !IsRateLimited(err) || sdkErr.RetryAfter != 4*time.Second {
		t.Fatalf("err = %#v", err)
	}
}

func TestMetaAndRegisterWebhookSubscription(t *testing.T) {
	var gotBody WebhookRegisterRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/meta":
			w.Write([]byte(`{"name":"waga","version":"0.17.0","features":["event.message.from_me","media.hosted"]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/webhook":
			json.NewDecoder(r.Body).Decode(&gotBody)
			w.Write([]byte(`{"success":true}`))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
	}))
	defer server.Close()
	client := NewClient(WithBaseURL(server.URL+"/api/v1"), WithToken("t"))

	m, err := client.Meta(context.Background())
	if err != nil || m.Version != "0.17.0" || !m.HasFeature("event.message.from_me") || m.HasFeature("send.retry_after") {
		t.Fatalf("meta = %+v, %v", m, err)
	}
	if err := client.RegisterWebhookSubscription(context.Background(), "https://x.example/h", "sec",
		WebhookEventMessageIncoming, WebhookEventMessageFromMe); err != nil {
		t.Fatal(err)
	}
	if gotBody.Url != "https://x.example/h" || len(gotBody.Events) != 2 || gotBody.Events[1] != "message.from_me" {
		t.Fatalf("body = %+v", gotBody)
	}
}
