package waga

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
	"sync"
)

// Client is the main SDK client for interacting with the WhatsApp Gateway API.
// It provides methods for authentication, messaging, webhook management, and session control.
//
// The client is safe for concurrent use.
type Client struct {
	baseURL    string
	httpClient *http.Client
	mu         sync.RWMutex // guards token
	token      string
	userAgent  string
}

// NewClient creates a new SDK client with the given options.
//
// The client can be configured with functional options:
//
//	client := waga.NewClient(
//	    waga.WithBaseURL("https://api.example.com"),
//	    waga.WithTimeout(60*time.Second),
//	    waga.WithToken("existing-jwt-token"),
//	)
//
// By default, the client uses:
//   - Base URL: http://localhost:3000/api/v1
//   - Timeout: 30 seconds
//   - User-Agent: WhatsApp-Gateway-SDK-Go/1.0
func NewClient(opts ...Option) *Client {
	c := &Client{
		baseURL:   DefaultBaseURL,
		userAgent: DefaultUserAgent,
		httpClient: &http.Client{
			Timeout: DefaultTimeout,
		},
	}

	for _, opt := range opts {
		opt(c)
	}

	return c
}

// SetToken sets the JWT token for authentication.
// Use this method if you already have a valid token from a previous registration.
// The token will be used for all subsequent API requests that require authentication.
func (c *Client) SetToken(token string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.token = token
}

// GetToken returns the current JWT token stored in the client.
// Returns an empty string if no token has been set.
func (c *Client) GetToken() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.token
}

// Register registers a new phone number with the WhatsApp Gateway service.
// It retrieves and stores a JWT token for subsequent API requests.
//
// The phoneNumber should be in international format without the "+" symbol
// (e.g., "6281234567890"). The secretKey is provided by the gateway service.
//
// After successful registration, the token is automatically stored in the client
// and used for all authenticated requests.
func (c *Client) Register(ctx context.Context, phoneNumber, secretKey string) (*RegisterResponse, error) {
	reqBody := RegisterRequest{
		PhoneNumber: phoneNumber,
		SecretKey:   secretKey,
	}

	var resp RegisterResponse
	if err := c.doRequest(ctx, http.MethodPost, "/register", reqBody, &resp, false); err != nil {
		return nil, err
	}

	// Store token for subsequent requests
	c.SetToken(resp.Token)
	return &resp, nil
}

// GetQRCode generates a QR code for WhatsApp login.
// The format parameter specifies the response format:
//   - "json": returns a base64-encoded PNG image
//   - "html": returns an HTML img tag with the embedded QR code
//
// The QR code can be displayed to users for scanning with the WhatsApp mobile app
// to link their account. The QR code expires after the duration specified in ExpiresIn.
//
// Requires authentication (call Register or SetToken first).
func (c *Client) GetQRCode(ctx context.Context, format string) (*LoginQrResponse, error) {
	if err := c.checkAuth(); err != nil {
		return nil, err
	}

	var resp LoginQrResponse
	if err := c.doRequest(ctx, http.MethodPost, "/login/qr_code/"+format, nil, &resp, true); err != nil {
		return nil, err
	}
	return &resp, nil
}

// GetPairCode generates a pair code for WhatsApp login.
// The pair code is an 8-character code that can be used to link the device
// without scanning a QR code. Users can enter the code in WhatsApp > Linked Devices.
//
// The pair code expires after the duration specified in ExpiresIn.
//
// Requires authentication (call Register or SetToken first).
func (c *Client) GetPairCode(ctx context.Context) (*LoginPairResponse, error) {
	if err := c.checkAuth(); err != nil {
		return nil, err
	}

	var resp LoginPairResponse
	if err := c.doRequest(ctx, http.MethodPost, "/login/pair_code", nil, &resp, true); err != nil {
		return nil, err
	}
	return &resp, nil
}

// GetLoginStatus returns the current WhatsApp session status.
// It checks whether the WhatsApp session is authenticated and active.
//
// Requires authentication (call Register or SetToken first).
func (c *Client) GetLoginStatus(ctx context.Context) (*LoginStatus, error) {
	if err := c.checkAuth(); err != nil {
		return nil, err
	}

	var resp LoginStatus
	if err := c.doRequest(ctx, http.MethodGet, "/login/status", nil, &resp, true); err != nil {
		return nil, err
	}
	return &resp, nil
}

// Logout logs out from the current WhatsApp session.
// This disconnects the WhatsApp account and invalidates the session.
// After logging out, you'll need to authenticate again using GetQRCode or GetPairCode.
//
// Requires authentication (call Register or SetToken first).
func (c *Client) Logout(ctx context.Context) error {
	if err := c.checkAuth(); err != nil {
		return err
	}

	var resp SuccessResponse
	return c.doRequest(ctx, http.MethodPost, "/logout", nil, &resp, true)
}

// Reconnect attempts to reconnect to the existing WhatsApp session.
// Use this method if the connection to WhatsApp has been lost but the session
// is still valid. It attempts to restore the connection without requiring re-authentication.
//
// Requires authentication (call Register or SetToken first).
func (c *Client) Reconnect(ctx context.Context) error {
	if err := c.checkAuth(); err != nil {
		return err
	}

	var resp SuccessResponse
	return c.doRequest(ctx, http.MethodPost, "/session/reconnect", nil, &resp, true)
}

// SendText sends a text message to the specified recipient.
//
// The msisdn parameter should be the recipient's phone number in WhatsApp JID format.
// Use the FormatMSISDN() helper function to convert a phone number to the correct format:
//
//	msisdn := waga.FormatMSISDN("6281234567890")  // "6281234567890@s.whatsapp.net"
//
// For group messages, use the group ID in the format "groupId@g.us".
//
// Requires authentication (call Register or SetToken first).
func (c *Client) SendText(ctx context.Context, msisdn, message string, opts ...SendOption) (*SendMessageResponse, error) {
	if err := c.checkAuth(); err != nil {
		return nil, err
	}

	cfg := newSendConfig(opts)
	reqBody := SendMessageTextRequest{
		Chat:          cfg.chat,
		Msisdn:        msisdn,
		Message:       message,
		ReplyToID:     cfg.replyToID,
		ReplyToSender: cfg.replyToSender,
		ReplyToText:   cfg.replyToText,
		Mentions:      cfg.mentions,
	}

	var resp SendMessageResponse
	if err := c.doRequest(ctx, http.MethodPost, "/message/text", reqBody, &resp, true, cfg.headers()...); err != nil {
		return nil, err
	}
	return &resp, nil
}

// writeSendContext writes the shared chat/reply/mentions multipart form fields
// carried by every media send. mentions are written as repeated fields (one
// "mentions" part per entry) because the gateway binds them to a []string;
// comma-joining would be parsed as a single mention.
func writeSendContext(w *multipart.Writer, cfg sendConfig) error {
	fields := []struct{ name, value string }{
		{"chat", cfg.chat},
		{"reply_to_id", cfg.replyToID},
		{"reply_to_sender", cfg.replyToSender},
		{"reply_to_text", cfg.replyToText},
	}
	for _, f := range fields {
		if f.value == "" {
			continue
		}
		if err := w.WriteField(f.name, f.value); err != nil {
			return fmt.Errorf("failed to write %s field: %w", f.name, err)
		}
	}
	for _, m := range cfg.mentions {
		if err := w.WriteField("mentions", m); err != nil {
			return fmt.Errorf("failed to write mentions field: %w", err)
		}
	}
	return nil
}

// SendImage sends an image message to the specified recipient.
//
// The msisdn parameter should be the recipient's phone number in WhatsApp JID format.
// The image parameter is an io.Reader containing the image data (JPEG, PNG, etc.).
// The caption parameter is optional text to accompany the image.
// The isViewOnce parameter, if true, sends the image as a view-once media that disappears
// after being viewed.
//
// Example:
//
//	file, _ := os.Open("image.jpg")
//	defer file.Close()
//	resp, err := client.SendImage(ctx, msisdn, file, "Check this out!", false)
//
// Requires authentication (call Register or SetToken first).
func (c *Client) SendImage(ctx context.Context, msisdn string, image io.Reader, caption string, isViewOnce bool, opts ...SendOption) (*SendMessageResponse, error) {
	if err := c.checkAuth(); err != nil {
		return nil, err
	}

	cfg := newSendConfig(opts)

	// Build multipart form
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	if b, ok := cfg.multipartBoundary(); ok {
		if err := writer.SetBoundary(b); err != nil {
			return nil, fmt.Errorf("failed to set multipart boundary: %w", err)
		}
	}

	// Add msisdn field
	if err := writer.WriteField("msisdn", msisdn); err != nil {
		return nil, fmt.Errorf("failed to write msisdn field: %w", err)
	}

	// Add chat/reply/mentions context
	if err := writeSendContext(writer, cfg); err != nil {
		return nil, err
	}

	// Add caption if provided
	if caption != "" {
		if err := writer.WriteField("caption", caption); err != nil {
			return nil, fmt.Errorf("failed to write caption field: %w", err)
		}
	}

	// Add is_view_once if true
	if isViewOnce {
		if err := writer.WriteField("is_view_once", "true"); err != nil {
			return nil, fmt.Errorf("failed to write is_view_once field: %w", err)
		}
	}

	// Add image file
	part, err := writer.CreateFormFile("image", "image.jpg")
	if err != nil {
		return nil, fmt.Errorf("failed to create image form file: %w", err)
	}
	if _, err := io.Copy(part, image); err != nil {
		return nil, fmt.Errorf("failed to copy image data: %w", err)
	}

	if err := writer.Close(); err != nil {
		return nil, fmt.Errorf("failed to close multipart writer: %w", err)
	}

	// Create request
	url := c.baseURL + "/message/image"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, &buf)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+c.GetToken())
	req.Header.Set("User-Agent", c.userAgent)
	if traceID := TraceIDFromContext(ctx); traceID != "" {
		req.Header.Set(TraceIDHeader, traceID)
	}
	setHeaders(req, cfg.headers())

	// Execute request
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response: %w", err)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, parseErrorResponse(body, resp)
	}

	var result SendMessageResponse
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, fmt.Errorf("failed to parse response: %w", err)
	}

	return &result, nil
}

// SendLocation sends a location message to the specified recipient.
//
// The msisdn parameter should be the recipient's phone number in WhatsApp JID format.
// The latitude and longitude specify the geographic coordinates.
// The name and address parameters are optional metadata for the location pin.
//
// Requires authentication (call Register or SetToken first).
func (c *Client) SendLocation(ctx context.Context, msisdn string, latitude, longitude float64, name, address string, opts ...SendOption) (*SendMessageResponse, error) {
	if err := c.checkAuth(); err != nil {
		return nil, err
	}

	cfg := newSendConfig(opts)
	reqBody := SendLocationMessageRequest{
		Chat:          cfg.chat,
		Msisdn:        msisdn,
		Latitude:      latitude,
		Longitude:     longitude,
		Name:          name,
		Address:       address,
		ReplyToID:     cfg.replyToID,
		ReplyToSender: cfg.replyToSender,
		ReplyToText:   cfg.replyToText,
		Mentions:      cfg.mentions,
	}

	var resp SendMessageResponse
	if err := c.doRequest(ctx, http.MethodPost, "/message/location", reqBody, &resp, true, cfg.headers()...); err != nil {
		return nil, err
	}
	return &resp, nil
}

// SendPoll sends a poll message to the specified recipient.
//
// The msisdn parameter should be the recipient's phone number in WhatsApp JID format.
// The question is the poll question text, and options is the list of answer choices.
// The selectableCount limits how many options a user can select (0 means no limit).
//
// Requires authentication (call Register or SetToken first).
func (c *Client) SendPoll(ctx context.Context, msisdn, question string, options []string, selectableCount int, opts ...SendOption) (*SendMessageResponse, error) {
	if err := c.checkAuth(); err != nil {
		return nil, err
	}

	cfg := newSendConfig(opts)
	reqBody := SendPollMessageRequest{
		Chat:            cfg.chat,
		Msisdn:          msisdn,
		Question:        question,
		Options:         options,
		SelectableCount: selectableCount,
		ReplyToID:       cfg.replyToID,
		ReplyToSender:   cfg.replyToSender,
		ReplyToText:     cfg.replyToText,
		Mentions:        cfg.mentions,
	}

	var resp SendMessageResponse
	if err := c.doRequest(ctx, http.MethodPost, "/message/poll", reqBody, &resp, true, cfg.headers()...); err != nil {
		return nil, err
	}
	return &resp, nil
}

// SendSticker sends a sticker message to the specified recipient.
//
// The msisdn parameter should be the recipient's phone number in WhatsApp JID format.
// The sticker parameter is an io.Reader containing the sticker data (WebP format).
//
// Example:
//
//	file, _ := os.Open("sticker.webp")
//	defer file.Close()
//	resp, err := client.SendSticker(ctx, msisdn, file)
//
// Requires authentication (call Register or SetToken first).
func (c *Client) SendSticker(ctx context.Context, msisdn string, sticker io.Reader, opts ...SendOption) (*SendMessageResponse, error) {
	if err := c.checkAuth(); err != nil {
		return nil, err
	}

	cfg := newSendConfig(opts)

	// Build multipart form
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	if b, ok := cfg.multipartBoundary(); ok {
		if err := writer.SetBoundary(b); err != nil {
			return nil, fmt.Errorf("failed to set multipart boundary: %w", err)
		}
	}

	// Add msisdn field
	if err := writer.WriteField("msisdn", msisdn); err != nil {
		return nil, fmt.Errorf("failed to write msisdn field: %w", err)
	}

	// Add chat/reply/mentions context
	if err := writeSendContext(writer, cfg); err != nil {
		return nil, err
	}

	// Add sticker file
	part, err := writer.CreateFormFile("sticker", "sticker.webp")
	if err != nil {
		return nil, fmt.Errorf("failed to create sticker form file: %w", err)
	}
	if _, err := io.Copy(part, sticker); err != nil {
		return nil, fmt.Errorf("failed to copy sticker data: %w", err)
	}

	if err := writer.Close(); err != nil {
		return nil, fmt.Errorf("failed to close multipart writer: %w", err)
	}

	// Create request
	url := c.baseURL + "/message/sticker"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, &buf)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+c.GetToken())
	req.Header.Set("User-Agent", c.userAgent)
	if traceID := TraceIDFromContext(ctx); traceID != "" {
		req.Header.Set(TraceIDHeader, traceID)
	}
	setHeaders(req, cfg.headers())

	// Execute request
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response: %w", err)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, parseErrorResponse(body, resp)
	}

	var result SendMessageResponse
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, fmt.Errorf("failed to parse response: %w", err)
	}

	return &result, nil
}

// SendAudio sends an audio message to the specified recipient.
//
// The audio parameter is an io.Reader containing the audio file bytes.
// If isPTT is true, WhatsApp renders the audio as a voice note bubble.
// If isViewOnce is true, the media is sent as view-once.
func (c *Client) SendAudio(ctx context.Context, msisdn string, audio io.Reader, isPTT, isViewOnce bool, opts ...SendOption) (*SendMessageResponse, error) {
	if err := c.checkAuth(); err != nil {
		return nil, err
	}

	cfg := newSendConfig(opts)

	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	if b, ok := cfg.multipartBoundary(); ok {
		if err := writer.SetBoundary(b); err != nil {
			return nil, fmt.Errorf("failed to set multipart boundary: %w", err)
		}
	}

	if err := writer.WriteField("msisdn", msisdn); err != nil {
		return nil, fmt.Errorf("failed to write msisdn field: %w", err)
	}
	if err := writeSendContext(writer, cfg); err != nil {
		return nil, err
	}
	if isPTT {
		if err := writer.WriteField("is_ptt", "true"); err != nil {
			return nil, fmt.Errorf("failed to write is_ptt field: %w", err)
		}
	}
	if isViewOnce {
		if err := writer.WriteField("is_view_once", "true"); err != nil {
			return nil, fmt.Errorf("failed to write is_view_once field: %w", err)
		}
	}

	part, err := writer.CreateFormFile("audio", "audio.ogg")
	if err != nil {
		return nil, fmt.Errorf("failed to create audio form file: %w", err)
	}
	if _, err := io.Copy(part, audio); err != nil {
		return nil, fmt.Errorf("failed to copy audio data: %w", err)
	}
	if err := writer.Close(); err != nil {
		return nil, fmt.Errorf("failed to close multipart writer: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/message/audio", &buf)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+c.GetToken())
	req.Header.Set("User-Agent", c.userAgent)
	if traceID := TraceIDFromContext(ctx); traceID != "" {
		req.Header.Set(TraceIDHeader, traceID)
	}
	setHeaders(req, cfg.headers())

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, parseErrorResponse(body, resp)
	}

	var result SendMessageResponse
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, fmt.Errorf("failed to parse response: %w", err)
	}
	return &result, nil
}

// SendVideo sends a video message to the specified recipient.
//
// The video parameter is an io.Reader containing the video file bytes.
// caption is optional. isGif toggles GIF-like rendering. isViewOnce controls
// view-once behavior.
func (c *Client) SendVideo(ctx context.Context, msisdn string, video io.Reader, caption string, isGif, isViewOnce bool, opts ...SendOption) (*SendMessageResponse, error) {
	if err := c.checkAuth(); err != nil {
		return nil, err
	}

	cfg := newSendConfig(opts)

	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	if b, ok := cfg.multipartBoundary(); ok {
		if err := writer.SetBoundary(b); err != nil {
			return nil, fmt.Errorf("failed to set multipart boundary: %w", err)
		}
	}

	if err := writer.WriteField("msisdn", msisdn); err != nil {
		return nil, fmt.Errorf("failed to write msisdn field: %w", err)
	}
	if err := writeSendContext(writer, cfg); err != nil {
		return nil, err
	}
	if caption != "" {
		if err := writer.WriteField("caption", caption); err != nil {
			return nil, fmt.Errorf("failed to write caption field: %w", err)
		}
	}
	if isGif {
		if err := writer.WriteField("is_gif", "true"); err != nil {
			return nil, fmt.Errorf("failed to write is_gif field: %w", err)
		}
	}
	if isViewOnce {
		if err := writer.WriteField("is_view_once", "true"); err != nil {
			return nil, fmt.Errorf("failed to write is_view_once field: %w", err)
		}
	}

	part, err := writer.CreateFormFile("video", "video.mp4")
	if err != nil {
		return nil, fmt.Errorf("failed to create video form file: %w", err)
	}
	if _, err := io.Copy(part, video); err != nil {
		return nil, fmt.Errorf("failed to copy video data: %w", err)
	}
	if err := writer.Close(); err != nil {
		return nil, fmt.Errorf("failed to close multipart writer: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/message/video", &buf)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+c.GetToken())
	req.Header.Set("User-Agent", c.userAgent)
	if traceID := TraceIDFromContext(ctx); traceID != "" {
		req.Header.Set(TraceIDHeader, traceID)
	}
	setHeaders(req, cfg.headers())

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, parseErrorResponse(body, resp)
	}

	var result SendMessageResponse
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, fmt.Errorf("failed to parse response: %w", err)
	}
	return &result, nil
}

// SendDocument sends a document message to the specified recipient.
//
// fileName and caption are optional. When fileName is empty, the gateway uses
// its own default naming.
func (c *Client) SendDocument(ctx context.Context, msisdn string, document io.Reader, fileName, caption string, opts ...SendOption) (*SendMessageResponse, error) {
	if err := c.checkAuth(); err != nil {
		return nil, err
	}

	cfg := newSendConfig(opts)

	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	if b, ok := cfg.multipartBoundary(); ok {
		if err := writer.SetBoundary(b); err != nil {
			return nil, fmt.Errorf("failed to set multipart boundary: %w", err)
		}
	}

	if err := writer.WriteField("msisdn", msisdn); err != nil {
		return nil, fmt.Errorf("failed to write msisdn field: %w", err)
	}
	if err := writeSendContext(writer, cfg); err != nil {
		return nil, err
	}
	if fileName != "" {
		if err := writer.WriteField("file_name", fileName); err != nil {
			return nil, fmt.Errorf("failed to write file_name field: %w", err)
		}
	}
	if caption != "" {
		if err := writer.WriteField("caption", caption); err != nil {
			return nil, fmt.Errorf("failed to write caption field: %w", err)
		}
	}

	part, err := writer.CreateFormFile("document", "document.bin")
	if err != nil {
		return nil, fmt.Errorf("failed to create document form file: %w", err)
	}
	if _, err := io.Copy(part, document); err != nil {
		return nil, fmt.Errorf("failed to copy document data: %w", err)
	}
	if err := writer.Close(); err != nil {
		return nil, fmt.Errorf("failed to close multipart writer: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/message/document", &buf)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+c.GetToken())
	req.Header.Set("User-Agent", c.userAgent)
	if traceID := TraceIDFromContext(ctx); traceID != "" {
		req.Header.Set(TraceIDHeader, traceID)
	}
	setHeaders(req, cfg.headers())

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, parseErrorResponse(body, resp)
	}

	var result SendMessageResponse
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, fmt.Errorf("failed to parse response: %w", err)
	}
	return &result, nil
}

// EditMessage edits a previously sent message.
// It replaces the message content with newMessage.
//
// The msisdn is the recipient's phone number, and messageID is the ID of the message
// to edit (returned by SendText or SendImage).
//
// Requires authentication (call Register or SetToken first).
func (c *Client) EditMessage(ctx context.Context, msisdn, messageID, newMessage string) error {
	if err := c.checkAuth(); err != nil {
		return err
	}

	reqBody := MessageEditRequest{
		Msisdn:     msisdn,
		MessageId:  messageID,
		NewMessage: newMessage,
	}

	var resp SuccessResponse
	return c.doRequest(ctx, http.MethodPut, "/message", reqBody, &resp, true)
}

// DeleteMessage deletes a previously sent message.
// The message will be removed from the chat for both sender and recipient.
//
// The msisdn is the recipient's phone number, and messageID is the ID of the message
// to delete (returned by SendText or SendImage).
//
// Requires authentication (call Register or SetToken first).
func (c *Client) DeleteMessage(ctx context.Context, msisdn, messageID string) error {
	if err := c.checkAuth(); err != nil {
		return err
	}

	reqBody := MessageDeleteRequest{
		Msisdn:    msisdn,
		MessageId: messageID,
	}

	var resp SuccessResponse
	return c.doRequest(ctx, http.MethodDelete, "/message", reqBody, &resp, true)
}

// React adds a reaction emoji to a previously sent message.
// The emoji will appear on the message for all participants in the chat.
//
// The msisdn is the recipient's phone number, messageID is the ID of the message
// to react to, and emoji is the emoji character(s) to use (e.g., "👍", "❤️").
//
// Requires authentication (call Register or SetToken first).
func (c *Client) React(ctx context.Context, msisdn, messageID, emoji string, senderMsisdn ...string) error {
	if err := c.checkAuth(); err != nil {
		return err
	}

	reqBody := MessageReactRequest{
		Msisdn:    msisdn,
		MessageId: messageID,
		Emoji:     emoji,
	}
	if len(senderMsisdn) > 0 && senderMsisdn[0] != "" {
		reqBody.SenderMsisdn = senderMsisdn[0]
	}

	var resp SuccessResponse
	return c.doRequest(ctx, http.MethodPost, "/message/react", reqBody, &resp, true)
}

// CheckContact validates whether a recipient is registered on WhatsApp.
//
// The msisdn argument can be a plain phone number or WhatsApp JID; the gateway
// normalizes it and returns canonical JID details.
func (c *Client) CheckContact(ctx context.Context, msisdn string) (*ContactCheckResponse, error) {
	if err := c.checkAuth(); err != nil {
		return nil, err
	}

	var resp ContactCheckResponse
	path := "/contact/check?msisdn=" + url.QueryEscape(msisdn)
	if err := c.doRequest(ctx, http.MethodGet, path, nil, &resp, true); err != nil {
		return nil, err
	}
	return &resp, nil
}

// ListContacts returns a page of the account's locally-synced contacts. limit
// (gateway default 100, max 500) and offset paginate the result. An empty
// address book is not an error — this endpoint never 404s on empty.
//
// Requires authentication (call Register or SetToken first).
func (c *Client) ListContacts(ctx context.Context, limit, offset int) (*ContactListResponse, error) {
	if err := c.checkAuth(); err != nil {
		return nil, err
	}

	path := fmt.Sprintf("/contact/?limit=%d&offset=%d", limit, offset)
	var resp ContactListResponse
	if err := c.doRequest(ctx, http.MethodGet, path, nil, &resp, true); err != nil {
		return nil, err
	}
	return &resp, nil
}

// GetContactInfo returns a server-side profile lookup for one user: status text,
// current picture id, verified business name, linked-device count, and lid.
//
// chat is the canonical recipient (a bare number, "@s.whatsapp.net", or "@lid").
//
// Requires authentication (call Register or SetToken first).
func (c *Client) GetContactInfo(ctx context.Context, chat string) (*ContactInfoResponse, error) {
	if err := c.checkAuth(); err != nil {
		return nil, err
	}

	path := "/contact/info?chat=" + url.QueryEscape(chat)
	var resp ContactInfoResponse
	if err := c.doRequest(ctx, http.MethodGet, path, nil, &resp, true); err != nil {
		return nil, err
	}
	return &resp, nil
}

// GetAvatar returns a chat's profile picture (user or group). preview requests
// the low-res thumbnail instead of the full-resolution image.
//
// The returned AvatarResponse.ID doubles as an ETag. Pass it back on a later
// call as the optional priorID to enable conditional fetching: if the picture is
// unchanged the gateway replies 304 and this method returns ErrNotModified
// (check with errors.Is(err, waga.ErrNotModified)). A chat with no picture
// returns ErrNotFound (404); a hidden picture returns ErrForbidden (403).
//
// Requires authentication (call Register or SetToken first).
func (c *Client) GetAvatar(ctx context.Context, chat string, preview bool, priorID ...string) (*AvatarResponse, error) {
	if err := c.checkAuth(); err != nil {
		return nil, err
	}

	path := "/contact/avatar?chat=" + url.QueryEscape(chat)
	if preview {
		path += "&preview=true"
	}

	var headers []reqHeader
	if len(priorID) > 0 && priorID[0] != "" {
		headers = append(headers, reqHeader{"If-None-Match", `"` + priorID[0] + `"`})
	}

	var resp AvatarResponse
	if err := c.doRequest(ctx, http.MethodGet, path, nil, &resp, true, headers...); err != nil {
		var se *SDKError
		if errors.As(err, &se) && se.Code == http.StatusNotModified {
			return nil, ErrNotModified
		}
		return nil, err
	}
	return &resp, nil
}

// ListGroups returns the account's joined groups as lightweight summaries (no
// participant roster; use GetGroupInfo for one group's full detail).
//
// This is a server-hitting read subject to a per-account budget; when the budget
// is exhausted the gateway returns 429 (ErrRateLimited).
//
// Requires authentication (call Register or SetToken first).
func (c *Client) ListGroups(ctx context.Context) (*GroupListResponse, error) {
	if err := c.checkAuth(); err != nil {
		return nil, err
	}

	var resp GroupListResponse
	if err := c.doRequest(ctx, http.MethodGet, "/group/", nil, &resp, true); err != nil {
		return nil, err
	}
	return &resp, nil
}

// GetGroupInfo returns a single group's full detail plus its participant roster.
//
// chat must be a group JID ("@g.us"). The account must be a member: a non-member
// group returns ErrForbidden (403), an absent group returns ErrNotFound (404).
//
// Requires authentication (call Register or SetToken first).
func (c *Client) GetGroupInfo(ctx context.Context, chat string) (*GroupInfoResponse, error) {
	if err := c.checkAuth(); err != nil {
		return nil, err
	}

	path := "/group/info?chat=" + url.QueryEscape(chat)
	var resp GroupInfoResponse
	if err := c.doRequest(ctx, http.MethodGet, path, nil, &resp, true); err != nil {
		return nil, err
	}
	return &resp, nil
}

// MarkRead marks one or more messages in a chat as read (blue ticks).
//
// chat is the canonical recipient. sender is the message author's JID/number and
// is required for group chats (pass "" for one-to-one chats).
//
// Requires authentication (call Register or SetToken first).
func (c *Client) MarkRead(ctx context.Context, chat string, messageIDs []string, sender string) error {
	if err := c.checkAuth(); err != nil {
		return err
	}

	reqBody := MarkReadRequest{
		Chat:       chat,
		MessageIDs: messageIDs,
		Sender:     sender,
	}

	var resp SuccessResponse
	return c.doRequest(ctx, http.MethodPost, "/message/read", reqBody, &resp, true)
}

// SendChatPresence sets the typing indicator in a chat. state must be one of
// PresenceComposing ("typing…"), PresenceRecording ("recording audio…"), or
// PresencePaused (cleared).
//
// chat is the canonical recipient.
//
// Requires authentication (call Register or SetToken first).
func (c *Client) SendChatPresence(ctx context.Context, chat, state string) error {
	if err := c.checkAuth(); err != nil {
		return err
	}

	reqBody := ChatPresenceRequest{Chat: chat, State: state}

	var resp SuccessResponse
	return c.doRequest(ctx, http.MethodPost, "/chat/presence", reqBody, &resp, true)
}

// CreateGroup creates a group, or a community when req.IsCommunity is set. The
// response carries the new group's info plus a per-participant Results slice
// (invited/failed members are reported there, not as an error).
//
// Group/community management is gated server-side by GROUP_MANAGEMENT_ENABLED;
// when disabled the whole mutation surface is unregistered (404).
//
// Requires authentication (call Register or SetToken first).
func (c *Client) CreateGroup(ctx context.Context, req CreateGroupRequest) (*CreateGroupResponse, error) {
	if err := c.checkAuth(); err != nil {
		return nil, err
	}

	var resp CreateGroupResponse
	if err := c.doRequest(ctx, http.MethodPost, "/group/", req, &resp, true); err != nil {
		return nil, err
	}
	return &resp, nil
}

// LeaveGroup leaves a group. chat must be a group JID ("@g.us"). Allowed for
// non-admins.
//
// Requires authentication (call Register or SetToken first).
func (c *Client) LeaveGroup(ctx context.Context, chat string) error {
	if err := c.checkAuth(); err != nil {
		return err
	}

	body := struct {
		Chat string `json:"chat"`
	}{chat}
	return c.doRequest(ctx, http.MethodPost, "/group/leave", body, nil, true)
}

// UpdateGroupParticipants mutates a group's roster. action is one of "add",
// "remove", "promote", or "demote". chat must be a group JID ("@g.us").
//
// Partial success is a 200: inspect the returned Results for each participant's
// status ("ok", "invited" when a privacy-blocked add became an invite, or
// "failed" with a Code). "add" is gated server-side by
// GROUP_ADD_PARTICIPANTS_ENABLED (403 when disabled).
//
// Requires authentication (call Register or SetToken first).
func (c *Client) UpdateGroupParticipants(ctx context.Context, chat, action string, participants []string) (*GroupParticipantsResponse, error) {
	if err := c.checkAuth(); err != nil {
		return nil, err
	}

	body := struct {
		Chat         string   `json:"chat"`
		Action       string   `json:"action"`
		Participants []string `json:"participants"`
	}{chat, action, participants}

	var resp GroupParticipantsResponse
	if err := c.doRequest(ctx, http.MethodPost, "/group/participants", body, &resp, true); err != nil {
		return nil, err
	}
	return &resp, nil
}

// SetGroupSettings toggles group-level settings. Pass a non-nil announce (only
// admins can send) and/or locked (only admins can edit group info); at least one
// must be supplied. chat must be a group JID ("@g.us").
//
// Requires authentication (call Register or SetToken first).
func (c *Client) SetGroupSettings(ctx context.Context, chat string, announce, locked *bool) (*GroupSettingsResponse, error) {
	if err := c.checkAuth(); err != nil {
		return nil, err
	}

	body := struct {
		Chat     string `json:"chat"`
		Announce *bool  `json:"announce,omitempty"`
		Locked   *bool  `json:"locked,omitempty"`
	}{chat, announce, locked}

	var resp GroupSettingsResponse
	if err := c.doRequest(ctx, http.MethodPatch, "/group/settings", body, &resp, true); err != nil {
		return nil, err
	}
	return &resp, nil
}

// SetGroupName sets a group's name (subject), max 25 characters. chat must be a
// group JID ("@g.us").
//
// Requires authentication (call Register or SetToken first).
func (c *Client) SetGroupName(ctx context.Context, chat, name string) error {
	if err := c.checkAuth(); err != nil {
		return err
	}

	body := struct {
		Chat string `json:"chat"`
		Name string `json:"name"`
	}{chat, name}
	return c.doRequest(ctx, http.MethodPatch, "/group/name", body, nil, true)
}

// SetGroupTopic sets a group's topic (description), max 512 characters; an empty
// topic clears it. chat must be a group JID ("@g.us").
//
// Requires authentication (call Register or SetToken first).
func (c *Client) SetGroupTopic(ctx context.Context, chat, topic string) error {
	if err := c.checkAuth(); err != nil {
		return err
	}

	body := struct {
		Chat  string `json:"chat"`
		Topic string `json:"topic"`
	}{chat, topic}
	return c.doRequest(ctx, http.MethodPatch, "/group/topic", body, nil, true)
}

// SetGroupPhoto sets a group's photo from a JPEG stream. chat must be a group
// JID ("@g.us").
//
// Requires authentication (call Register or SetToken first).
func (c *Client) SetGroupPhoto(ctx context.Context, chat string, jpeg io.Reader) (*GroupPhotoResponse, error) {
	if err := c.checkAuth(); err != nil {
		return nil, err
	}

	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	if err := writer.WriteField("chat", chat); err != nil {
		return nil, fmt.Errorf("failed to write chat field: %w", err)
	}
	part, err := writer.CreateFormFile("photo", "photo.jpg")
	if err != nil {
		return nil, fmt.Errorf("failed to create photo form file: %w", err)
	}
	if _, err := io.Copy(part, jpeg); err != nil {
		return nil, fmt.Errorf("failed to copy photo data: %w", err)
	}
	if err := writer.Close(); err != nil {
		return nil, fmt.Errorf("failed to close multipart writer: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPut, c.baseURL+"/group/photo", &buf)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+c.GetToken())
	req.Header.Set("User-Agent", c.userAgent)
	if traceID := TraceIDFromContext(ctx); traceID != "" {
		req.Header.Set(TraceIDHeader, traceID)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, parseErrorResponse(respBody, resp)
	}

	var result GroupPhotoResponse
	if err := json.Unmarshal(respBody, &result); err != nil {
		return nil, fmt.Errorf("failed to parse response: %w", err)
	}
	return &result, nil
}

// DeleteGroupPhoto removes a group's photo. chat must be a group JID ("@g.us").
//
// Requires authentication (call Register or SetToken first).
func (c *Client) DeleteGroupPhoto(ctx context.Context, chat string) (*GroupPhotoResponse, error) {
	if err := c.checkAuth(); err != nil {
		return nil, err
	}

	path := "/group/photo?chat=" + url.QueryEscape(chat)
	var resp GroupPhotoResponse
	if err := c.doRequest(ctx, http.MethodDelete, path, nil, &resp, true); err != nil {
		return nil, err
	}
	return &resp, nil
}

// GetGroupInviteLink returns a group's admin invite link. chat must be a group
// JID ("@g.us").
//
// Requires authentication (call Register or SetToken first).
func (c *Client) GetGroupInviteLink(ctx context.Context, chat string) (*GroupInviteLinkResponse, error) {
	if err := c.checkAuth(); err != nil {
		return nil, err
	}

	path := "/group/invite?chat=" + url.QueryEscape(chat)
	var resp GroupInviteLinkResponse
	if err := c.doRequest(ctx, http.MethodGet, path, nil, &resp, true); err != nil {
		return nil, err
	}
	return &resp, nil
}

// ResetGroupInviteLink revokes a group's current invite link and returns a
// freshly generated one. chat must be a group JID ("@g.us").
//
// Requires authentication (call Register or SetToken first).
func (c *Client) ResetGroupInviteLink(ctx context.Context, chat string) (*GroupInviteLinkResponse, error) {
	if err := c.checkAuth(); err != nil {
		return nil, err
	}

	body := struct {
		Chat string `json:"chat"`
	}{chat}
	var resp GroupInviteLinkResponse
	if err := c.doRequest(ctx, http.MethodPost, "/group/invite/reset", body, &resp, true); err != nil {
		return nil, err
	}
	return &resp, nil
}

// GetGroupInviteInfo previews the group behind an invite code without joining.
// code accepts a full chat.whatsapp.com link or a bare code. A revoked link
// returns an error matching ErrGone (410) — check with errors.Is(err, waga.ErrGone).
//
// Requires authentication (call Register or SetToken first).
func (c *Client) GetGroupInviteInfo(ctx context.Context, code string) (*GroupInfoResponse, error) {
	if err := c.checkAuth(); err != nil {
		return nil, err
	}

	path := "/group/invite/info?code=" + url.QueryEscape(code)
	var resp GroupInfoResponse
	if err := c.doRequest(ctx, http.MethodGet, path, nil, &resp, true); err != nil {
		return nil, err
	}
	return &resp, nil
}

// JoinGroup joins a group by invite code (a full chat.whatsapp.com link or a
// bare code). This mass-join vector is gated server-side by
// GROUP_JOIN_VIA_LINK_ENABLED (403 when disabled).
//
// Requires authentication (call Register or SetToken first).
func (c *Client) JoinGroup(ctx context.Context, code string) (*JoinGroupResponse, error) {
	if err := c.checkAuth(); err != nil {
		return nil, err
	}

	body := struct {
		Code string `json:"code"`
	}{code}
	var resp JoinGroupResponse
	if err := c.doRequest(ctx, http.MethodPost, "/group/join", body, &resp, true); err != nil {
		return nil, err
	}
	return &resp, nil
}

// ListJoinRequests lists a group's pending join requests. chat must be a group
// JID ("@g.us").
//
// Requires authentication (call Register or SetToken first).
func (c *Client) ListJoinRequests(ctx context.Context, chat string) (*GroupJoinRequestsResponse, error) {
	if err := c.checkAuth(); err != nil {
		return nil, err
	}

	path := "/group/requests?chat=" + url.QueryEscape(chat)
	var resp GroupJoinRequestsResponse
	if err := c.doRequest(ctx, http.MethodGet, path, nil, &resp, true); err != nil {
		return nil, err
	}
	return &resp, nil
}

// ReviewJoinRequests approves or rejects pending join requests. action is
// "approve" or "reject". chat must be a group JID ("@g.us").
//
// Partial success is a 200: inspect the returned Results for each participant.
//
// Requires authentication (call Register or SetToken first).
func (c *Client) ReviewJoinRequests(ctx context.Context, chat, action string, participants []string) (*GroupJoinRequestsActionResponse, error) {
	if err := c.checkAuth(); err != nil {
		return nil, err
	}

	body := struct {
		Chat         string   `json:"chat"`
		Action       string   `json:"action"`
		Participants []string `json:"participants"`
	}{chat, action, participants}

	var resp GroupJoinRequestsActionResponse
	if err := c.doRequest(ctx, http.MethodPost, "/group/requests", body, &resp, true); err != nil {
		return nil, err
	}
	return &resp, nil
}

// LinkSubGroup links a sub-group under a parent community. chat is the parent
// community JID and childJID is the sub-group JID (both "@g.us").
//
// Requires authentication (call Register or SetToken first).
func (c *Client) LinkSubGroup(ctx context.Context, chat, childJID string) error {
	if err := c.checkAuth(); err != nil {
		return err
	}

	body := struct {
		Chat     string `json:"chat"`
		ChildJID string `json:"child_jid"`
	}{chat, childJID}
	return c.doRequest(ctx, http.MethodPost, "/community/subgroups", body, nil, true)
}

// UnlinkSubGroup unlinks a sub-group from its parent community. chat is the
// parent community JID and childJID is the sub-group JID (both "@g.us").
//
// Requires authentication (call Register or SetToken first).
func (c *Client) UnlinkSubGroup(ctx context.Context, chat, childJID string) error {
	if err := c.checkAuth(); err != nil {
		return err
	}

	path := "/community/subgroups?chat=" + url.QueryEscape(chat) + "&child=" + url.QueryEscape(childJID)
	return c.doRequest(ctx, http.MethodDelete, path, nil, nil, true)
}

// ListSubGroups lists the sub-groups linked under a community. chat must be the
// community JID ("@g.us"). An empty list is not an error.
//
// Requires authentication (call Register or SetToken first).
func (c *Client) ListSubGroups(ctx context.Context, chat string) (*SubGroupListResponse, error) {
	if err := c.checkAuth(); err != nil {
		return nil, err
	}

	path := "/community/subgroups?chat=" + url.QueryEscape(chat)
	var resp SubGroupListResponse
	if err := c.doRequest(ctx, http.MethodGet, path, nil, &resp, true); err != nil {
		return nil, err
	}
	return &resp, nil
}

// ListCommunityParticipants lists every participant across a community's linked
// groups. chat must be the community JID ("@g.us").
//
// Requires authentication (call Register or SetToken first).
func (c *Client) ListCommunityParticipants(ctx context.Context, chat string) (*CommunityParticipantsResponse, error) {
	if err := c.checkAuth(); err != nil {
		return nil, err
	}

	path := "/community/participants?chat=" + url.QueryEscape(chat)
	var resp CommunityParticipantsResponse
	if err := c.doRequest(ctx, http.MethodGet, path, nil, &resp, true); err != nil {
		return nil, err
	}
	return &resp, nil
}

// GetIncomingMessages fetches the most recent incoming messages buffered by the
// gateway for the authenticated session, newest first.
//
// The limit parameter caps the number of messages returned. If limit <= 0, the
// gateway substitutes its default (10). Values above the gateway's maximum (50)
// are clamped server-side.
//
// Requires authentication (call Register or SetToken first).
func (c *Client) GetIncomingMessages(ctx context.Context, limit int) (*IncomingMessagesResponse, error) {
	if err := c.checkAuth(); err != nil {
		return nil, err
	}

	path := fmt.Sprintf("/message/incoming?limit=%d", limit)
	var resp IncomingMessagesResponse
	if err := c.doRequest(ctx, http.MethodGet, path, nil, &resp, true); err != nil {
		return nil, err
	}
	return &resp, nil
}

// GetJobStatus fetches the status of an asynchronously queued message job.
//
// When the gateway runs in queue mode, send endpoints return 202 Accepted
// with a job ID instead of a message ID. Use this method to poll the job
// until its Status is "completed" or "failed".
//
// Requires authentication (call Register or SetToken first).
func (c *Client) GetJobStatus(ctx context.Context, jobID string) (*JobStatusResponse, error) {
	if err := c.checkAuth(); err != nil {
		return nil, err
	}

	var resp JobStatusResponse
	if err := c.doRequest(ctx, http.MethodGet, "/message/job/"+url.PathEscape(jobID), nil, &resp, true); err != nil {
		return nil, err
	}
	return &resp, nil
}

// RegisterWebhook registers a URL to receive webhook events.
// Webhooks allow you to receive real-time notifications for incoming and outgoing messages.
//
// The url parameter is the endpoint where webhook events will be sent.
// The hmacSecret parameter is optional but highly recommended for verifying webhook
// signatures. If provided, all webhook payloads will include an X-Webhook-Signature
// header that can be verified using the WebhookVerifier.
//
// Requires authentication (call Register or SetToken first).
func (c *Client) RegisterWebhook(ctx context.Context, url, hmacSecret string) error {
	if err := c.checkAuth(); err != nil {
		return err
	}

	reqBody := WebhookRegisterRequest{
		Url:        url,
		HmacSecret: &hmacSecret,
	}

	var resp SuccessResponse
	return c.doRequest(ctx, http.MethodPost, "/webhook", reqBody, &resp, true)
}

// RegisterWebhookSubscription upserts one webhook subscription limited to
// the given event types. With no events it receives every event except the
// opt-in ones; message.from_me is delivered only when listed. Re-posting the
// same URL edits its filter and secret.
//
// Requires authentication (call Register or SetToken first).
func (c *Client) RegisterWebhookSubscription(ctx context.Context, url, hmacSecret string, events ...WebhookEventType) error {
	if err := c.checkAuth(); err != nil {
		return err
	}

	reqBody := WebhookRegisterRequest{
		Url:        url,
		HmacSecret: &hmacSecret,
	}
	for _, e := range events {
		reqBody.Events = append(reqBody.Events, string(e))
	}

	var resp SuccessResponse
	return c.doRequest(ctx, http.MethodPost, "/webhook", reqBody, &resp, true)
}

// Meta returns the gateway's version and active feature identifiers
// (GET /meta, gateway 0.17.0+). Use HasFeature to enable features without
// probing.
//
// Requires authentication (call Register or SetToken first).
func (c *Client) Meta(ctx context.Context) (*MetaResponse, error) {
	if err := c.checkAuth(); err != nil {
		return nil, err
	}

	var resp MetaResponse
	if err := c.doRequest(ctx, http.MethodGet, "/meta", nil, &resp, true); err != nil {
		return nil, err
	}
	return &resp, nil
}

// GetWebhook returns the currently registered webhook URL.
// Use this to check if a webhook is configured and retrieve its URL.
//
// Requires authentication (call Register or SetToken first).
func (c *Client) GetWebhook(ctx context.Context) (*WebhookResponse, error) {
	if err := c.checkAuth(); err != nil {
		return nil, err
	}

	var resp WebhookResponse
	if err := c.doRequest(ctx, http.MethodGet, "/webhook", nil, &resp, true); err != nil {
		return nil, err
	}
	return &resp, nil
}

// UnregisterWebhook removes the currently registered webhook URL.
// After calling this method, webhook events will no longer be sent to the previously
// configured endpoint.
//
// Requires authentication (call Register or SetToken first).
func (c *Client) UnregisterWebhook(ctx context.Context) error {
	if err := c.checkAuth(); err != nil {
		return err
	}

	var resp SuccessResponse
	return c.doRequest(ctx, http.MethodDelete, "/webhook", nil, &resp, true)
}

// Health checks the health status of the gateway service.
// This method does not require authentication and can be used to verify
// that the service is running and accessible.
func (c *Client) Health(ctx context.Context) (*HealthResponse, error) {
	var resp HealthResponse
	if err := c.doRequest(ctx, http.MethodGet, "/health", nil, &resp, false); err != nil {
		return nil, err
	}
	return &resp, nil
}

// doRequest performs an HTTP request and unmarshals the response
func (c *Client) doRequest(ctx context.Context, method, path string, body interface{}, result interface{}, requireAuth bool, headers ...reqHeader) error {
	var reqBody io.Reader
	if body != nil {
		jsonBody, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("failed to marshal request body: %w", err)
		}
		reqBody = bytes.NewReader(jsonBody)
	}

	url := c.baseURL + path
	req, err := http.NewRequestWithContext(ctx, method, url, reqBody)
	if err != nil {
		return fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", c.userAgent)
	if traceID := TraceIDFromContext(ctx); traceID != "" {
		req.Header.Set(TraceIDHeader, traceID)
	}
	setHeaders(req, headers)

	if requireAuth {
		token := c.GetToken()
		if token == "" {
			return ErrNotAuthenticated
		}
		req.Header.Set("Authorization", "Bearer "+token)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("failed to read response: %w", err)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return parseErrorResponse(respBody, resp)
	}

	if result != nil && len(respBody) > 0 {
		if err := json.Unmarshal(respBody, result); err != nil {
			return fmt.Errorf("failed to parse response: %w", err)
		}
	}

	return nil
}

func (c *Client) checkAuth() error {
	if c.GetToken() == "" {
		return ErrNotAuthenticated
	}
	return nil
}

// setHeaders applies extra request headers (e.g. Idempotency-Key) to req.
func setHeaders(req *http.Request, headers []reqHeader) {
	for _, h := range headers {
		req.Header.Set(h.key, h.value)
	}
}

// Additional response types

// LoginStatus represents the response from GetLoginStatus.
// The booleans describe the WhatsApp device-pairing/ban state, not API-token
// validity (a successful call already implies the token was accepted).
type LoginStatus struct {
	// LoggedIn is true when the WhatsApp device is linked and connected.
	// Prefer this over the deprecated Authenticated alias.
	LoggedIn bool `json:"logged_in"`
	// Authenticated is a deprecated alias for LoggedIn, kept for back-compat.
	Authenticated bool `json:"authenticated"`
	// Banned is true when the account is under a WhatsApp temporary ban.
	Banned bool `json:"banned"`
	// BanExpiresAt is the RFC3339 time the temporary ban lifts; empty unless Banned.
	BanExpiresAt string `json:"ban_expires_at,omitempty"`
}

// SuccessResponse represents a generic success response from API operations.
type SuccessResponse struct {
	// Success indicates whether the operation completed successfully
	Success bool `json:"success"`
}

// WebhookResponse represents the response from GetWebhook.
type WebhookResponse struct {
	// URL is the currently registered webhook endpoint
	URL string `json:"url"`
}

// HealthResponse represents the response from Health.
type HealthResponse struct {
	// Status is the health status of the service (e.g., "ok", "degraded")
	Status string `json:"status"`
	// Timestamp is the ISO 8601 timestamp of the health check
	Timestamp string `json:"timestamp"`
}

// Outgoing event type constants for convenience
const (
	// EventMessageQueued is emitted when a message is added to the queue
	EventMessageQueued = OutgoingEventMessageMessageQueued
	// EventMessageSent is emitted when a message is successfully sent
	EventMessageSent = OutgoingEventMessageMessageSent
	// EventMessageFailed is emitted when a message fails to send
	EventMessageFailed = OutgoingEventMessageMessageFailed
	// EventMessageIncoming is emitted when a message is received
	EventMessageIncoming = IncomingEventMessageMessageIncoming
)

// Incoming message type constants for convenience
const (
	// MessageTypeText represents a text message
	MessageTypeText = IncomingMessageTypeText
	// MessageTypeImage represents an image message
	MessageTypeImage = IncomingMessageTypeImage
	// MessageTypeVideo represents a video message
	MessageTypeVideo = IncomingMessageTypeVideo
	// MessageTypeAudio represents an audio message
	MessageTypeAudio = IncomingMessageTypeAudio
	// MessageTypeDocument represents a document message
	MessageTypeDocument = IncomingMessageTypeDocument
)

// Helper functions for working with MSISDNs

// FormatMSISDN formats a phone number to WhatsApp JID format for individual contacts.
// If the phoneNumber already contains "@", it is returned as-is.
// Otherwise, "@s.whatsapp.net" is appended to create a valid JID.
//
// Example:
//
//	msisdn := waga.FormatMSISDN("6281234567890")  // "6281234567890@s.whatsapp.net"
func FormatMSISDN(phoneNumber string) string {
	if strings.Contains(phoneNumber, "@") {
		return phoneNumber
	}
	return phoneNumber + "@s.whatsapp.net"
}

// FormatGroupID formats a group ID to WhatsApp group JID format.
// If the groupID already contains "@", it is returned as-is.
// Otherwise, "@g.us" is appended to create a valid group JID.
//
// Example:
//
//	groupID := waga.FormatGroupID("1234567890")  // "1234567890@g.us"
func FormatGroupID(groupID string) string {
	if strings.Contains(groupID, "@") {
		return groupID
	}
	return groupID + "@g.us"
}
