// Package push provides Web Push notification functionality for the Buckley PWA.
package push

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"sync"
	"time"

	webpush "github.com/SherClockHolmes/webpush-go"
)

// Subscription represents a push subscription from a browser.
type Subscription struct {
	ID        string    `json:"id"`
	Endpoint  string    `json:"endpoint"`
	Keys      Keys      `json:"keys"`
	Principal string    `json:"principal"`
	CreatedAt time.Time `json:"createdAt"`
	UserAgent string    `json:"userAgent,omitempty"`
}

// Keys contains the subscription encryption keys.
type Keys struct {
	P256dh string `json:"p256dh"`
	Auth   string `json:"auth"`
}

// Notification represents a push notification payload.
type Notification struct {
	Title   string               `json:"title"`
	Body    string               `json:"body"`
	Icon    string               `json:"icon,omitempty"`
	Badge   string               `json:"badge,omitempty"`
	Tag     string               `json:"tag,omitempty"`
	Data    map[string]any       `json:"data,omitempty"`
	Actions []NotificationAction `json:"actions,omitempty"`
}

// NotificationAction represents an action button on a notification.
type NotificationAction struct {
	Action string `json:"action"`
	Title  string `json:"title"`
	Icon   string `json:"icon,omitempty"`
}

// Store defines the interface for persisting push subscriptions.
type Store interface {
	SaveSubscription(sub *Subscription) error
	GetSubscription(id string) (*Subscription, error)
	GetSubscriptionsByPrincipal(principal string) ([]*Subscription, error)
	DeleteSubscription(id string) error
	ListSubscriptions() ([]*Subscription, error)
}

// Service manages push notifications.
type Service struct {
	mu sync.RWMutex

	store        Store
	vapidPublic  string
	vapidPrivate string
	subject      string // mailto: or https: URL for VAPID
	httpClient *http.Client // test-only override
	allowInsecureForTest bool
}

// Config configures the push notification service.
type Config struct {
	Store        Store
	VAPIDPublic  string // Base64 encoded public key
	VAPIDPrivate string // Base64 encoded private key
	Subject      string // mailto: or https: URL
}

// NewService creates a new push notification service.
func NewService(cfg Config) (*Service, error) {
	if cfg.Store == nil {
		return nil, fmt.Errorf("store required")
	}

	// If no VAPID keys provided, generate new ones
	vapidPublic := cfg.VAPIDPublic
	vapidPrivate := cfg.VAPIDPrivate

	if vapidPublic == "" || vapidPrivate == "" {
		pub, priv, err := GenerateVAPIDKeys()
		if err != nil {
			return nil, fmt.Errorf("failed to generate VAPID keys: %w", err)
		}
		vapidPublic = pub
		vapidPrivate = priv
	}

	subject := cfg.Subject
	if subject == "" {
		return nil, fmt.Errorf("push subject required: set BUCKLEY_PUSH_SUBJECT env var (e.g., mailto:admin@example.com)")
	}

	return &Service{
		store:        cfg.Store,
		vapidPublic:  vapidPublic,
		vapidPrivate: vapidPrivate,
		subject:      subject,
	}, nil
}

// VAPIDPublicKey returns the VAPID public key for client subscriptions.
func (s *Service) VAPIDPublicKey() string {
	return s.vapidPublic
}

// Subscribe registers a new push subscription.
func (s *Service) Subscribe(sub *Subscription) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	sub.CreatedAt = time.Now()
	return s.store.SaveSubscription(sub)
}

// Unsubscribe removes a push subscription.
func (s *Service) Unsubscribe(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.store.DeleteSubscription(id)
}

// SendToSubscription sends a notification to a specific subscription.
func (s *Service) SendToSubscription(ctx context.Context, sub *Subscription, notification *Notification) error {
	payload, err := json.Marshal(notification)
	if err != nil {
		return fmt.Errorf("failed to marshal notification: %w", err)
	}

	return s.sendPayloadToSubscription(ctx, sub, payload)
}

// ValidateEndpointURL ensures an endpoint uses HTTPS and cannot target a non-public IP.
func ValidateEndpointURL(ctx context.Context, raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" {
		return fmt.Errorf("endpoint must be an https URL with a host")
	}
	return validateHostIPs(ctx, u.Hostname())
}

func blockedIP(ip net.IP) bool {
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() || ip.IsMulticast()
}

func validateHostIPs(ctx context.Context, host string) error {
	if ip := net.ParseIP(host); ip != nil {
		if blockedIP(ip) {
			return fmt.Errorf("endpoint resolves to a prohibited IP address")
		}
		return nil
	}
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		// An unresolvable host cannot be dialed; the transport repeats this
		// check immediately before connecting, preventing DNS rebinding.
		return nil
	}
	if len(ips) == 0 {
		return fmt.Errorf("endpoint host has no addresses")
	}
	for _, addr := range ips {
		if blockedIP(addr.IP) {
			return fmt.Errorf("endpoint resolves to a prohibited IP address")
		}
	}
	return nil
}

func endpointTransport() *http.Transport {
	return &http.Transport{DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
		if err != nil {
			return nil, err
		}
		if len(ips) == 0 {
			return nil, fmt.Errorf("endpoint host has no addresses")
		}
		for _, addr := range ips {
			if blockedIP(addr.IP) {
				return nil, fmt.Errorf("endpoint resolves to a prohibited IP address")
			}
		}
		var lastErr error
		for _, addr := range ips {
			conn, err := (&net.Dialer{}).DialContext(ctx, network, net.JoinHostPort(addr.IP.String(), port))
			if err == nil {
				return conn, nil
			}
			lastErr = err
		}
		return nil, lastErr
	}}
}

func (s *Service) pushHTTPClient() *http.Client {
	if s.httpClient != nil {
		return s.httpClient
	}
	return &http.Client{
		Transport: endpointTransport(),
		Timeout:   15 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return fmt.Errorf("stopped after 10 redirects")
			}
			if err := ValidateEndpointURL(req.Context(), req.URL.String()); err != nil {
				return fmt.Errorf("invalid redirect endpoint: %w", err)
			}
			return nil
		},
	}
}

func (s *Service) sendPayloadToSubscription(ctx context.Context, sub *Subscription, payload []byte) error {
	if !s.allowInsecureForTest {
		if err := ValidateEndpointURL(ctx, sub.Endpoint); err != nil {
			return fmt.Errorf("invalid push endpoint: %w", err)
		}
	}
	wpSub := &webpush.Subscription{
		Endpoint: sub.Endpoint,
		Keys: webpush.Keys{
			P256dh: sub.Keys.P256dh,
			Auth:   sub.Keys.Auth,
		},
	}

	resp, err := webpush.SendNotificationWithContext(ctx, payload, wpSub, &webpush.Options{
		Subscriber:      s.subject,
		VAPIDPublicKey:  s.vapidPublic,
		VAPIDPrivateKey: s.vapidPrivate,
		TTL:             3600, // 1 hour
		Urgency:         webpush.UrgencyHigh,
		HTTPClient:      s.pushHTTPClient(),
	})
	if err != nil {
		return fmt.Errorf("failed to send notification: %w", err)
	}
	defer resp.Body.Close()

	// Handle subscription expiration
	if resp.StatusCode == 410 || resp.StatusCode == 404 {
		_ = s.store.DeleteSubscription(sub.ID)
		return fmt.Errorf("subscription expired or invalid")
	}

	if resp.StatusCode >= 400 {
		return fmt.Errorf("push service returned status %d", resp.StatusCode)
	}

	return nil
}

// SendToPrincipal sends a notification to all subscriptions for a principal.
func (s *Service) SendToPrincipal(ctx context.Context, principal string, notification *Notification) error {
	subs, err := s.store.GetSubscriptionsByPrincipal(principal)
	if err != nil {
		return err
	}

	return s.sendBatch(ctx, subs, notification)
}

// Broadcast sends a notification to all subscriptions.
func (s *Service) Broadcast(ctx context.Context, notification *Notification) error {
	subs, err := s.store.ListSubscriptions()
	if err != nil {
		return err
	}

	return s.sendBatch(ctx, subs, notification)
}

func (s *Service) sendBatch(ctx context.Context, subs []*Subscription, notification *Notification) error {
	if len(subs) == 0 {
		return nil
	}
	payload, err := json.Marshal(notification)
	if err != nil {
		return fmt.Errorf("failed to marshal notification: %w", err)
	}

	var lastErr error
	for _, sub := range subs {
		if err := s.sendPayloadToSubscription(ctx, sub, payload); err != nil {
			lastErr = err
		}
	}

	return lastErr
}

// GenerateVAPIDKeys generates a new VAPID key pair.
func GenerateVAPIDKeys() (publicKey, privateKey string, err error) {
	curve := elliptic.P256()
	key, err := ecdsa.GenerateKey(curve, rand.Reader)
	if err != nil {
		return "", "", err
	}

	// Encode private key
	privBytes, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return "", "", err
	}
	privateKey = base64.RawURLEncoding.EncodeToString(privBytes)

	// Encode public key (uncompressed point format)
	pubBytes := elliptic.Marshal(curve, key.PublicKey.X, key.PublicKey.Y)
	publicKey = base64.RawURLEncoding.EncodeToString(pubBytes)

	return publicKey, privateKey, nil
}
