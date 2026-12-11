package token

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"testing"

	"github.com/google/uuid"
)

// createEventOwner is a fixed 32-byte key, so the payload assertion does not
// depend on random key material.
func createEventOwner() PublicKey {
	key := make([]byte, ed25519.PublicKeySize)
	for i := range key {
		key[i] = byte(i + 1)
	}
	return PublicKey(key)
}

func TestNewTokenCreatedEvent(t *testing.T) {
	owner := createEventOwner()
	event := NewTokenCreatedEvent("TEST", "Test Token", "TEST", NewAmount(1000), owner, 6)

	if _, err := uuid.Parse(event.ID()); err != nil {
		t.Errorf("TokenCreatedEvent.ID() must be a UUID, got %q: %v", event.ID(), err)
	}
	if event.TokenID() != "TEST" {
		t.Errorf("TokenCreatedEvent.TokenID() = %s, want TEST", event.TokenID())
	}
	if event.Name() != "Test Token" {
		t.Errorf("TokenCreatedEvent.Name() = %q, want Test Token", event.Name())
	}
	if event.Symbol() != "TEST" {
		t.Errorf("TokenCreatedEvent.Symbol() = %q, want TEST", event.Symbol())
	}
	if got := event.TotalSupply().String(); got != "1000" {
		t.Errorf("TokenCreatedEvent.TotalSupply() = %s, want 1000", got)
	}
	if string(event.Owner()) != string(owner) {
		t.Errorf("TokenCreatedEvent.Owner() = %v, want %v", event.Owner(), owner)
	}
	if event.Decimals() != 6 {
		t.Errorf("TokenCreatedEvent.Decimals() = %d, want 6", event.Decimals())
	}
	if event.Timestamp().IsZero() {
		t.Error("TokenCreatedEvent.Timestamp() should not be zero")
	}
}

// TestNewTokenCreatedEvent_ExplicitZeroDecimals pins that decimals is copied
// verbatim: 0 is a valid explicit value and must not be turned into the
// default by the event layer.
func TestNewTokenCreatedEvent_ExplicitZeroDecimals(t *testing.T) {
	event := NewTokenCreatedEvent("ZERO", "Zero Decimals", "ZERO", NewAmount(5), createEventOwner(), 0)

	if event.Decimals() != 0 {
		t.Errorf("TokenCreatedEvent.Decimals() = %d, want 0", event.Decimals())
	}
}

func TestTokenCreatedEvent_EventMethods(t *testing.T) {
	owner := createEventOwner()
	event := NewTokenCreatedEvent("TEST", "Test Token", "TEST", NewAmount(1234), owner, 5)

	if event.EventType() != "token.create" {
		t.Errorf("EventType() = %s, want token.create", event.EventType())
	}
	if event.Module() != "token" {
		t.Errorf("Module() = %s, want token", event.Module())
	}
	if event.AggregateID() != "TEST" {
		t.Errorf("AggregateID() = %s, want TEST", event.AggregateID())
	}

	payload := event.Payload()
	if len(payload) == 0 {
		t.Fatal("Payload() should not be empty")
	}

	var fields map[string]interface{}
	if err := json.Unmarshal(payload, &fields); err != nil {
		t.Fatalf("Payload() is not valid JSON: %v", err)
	}
	want := map[string]interface{}{
		"name":         "Test Token",
		"symbol":       "TEST",
		"total_supply": "1234",
		"owner":        base64.StdEncoding.EncodeToString(owner),
		"decimals":     float64(5),
	}
	for key, value := range want {
		if fields[key] != value {
			t.Errorf("Payload()[%q] = %v, want %v", key, fields[key], value)
		}
	}
	if len(fields) != len(want) {
		t.Errorf("Payload() has %d fields, want %d: %v", len(fields), len(want), fields)
	}
	// Creation writes no chain block, so claiming one inside the payload would
	// be a lie that a reader could not distinguish from a real mint/transfer.
	if _, ok := fields["block_height"]; ok {
		t.Error("Payload() must not carry block_height: a create has no block")
	}

	// The payload is rendered into JSON responses and logs, so it must stay
	// printable rather than embedding raw key bytes.
	for _, r := range string(payload) {
		if r < 0x20 || r == 0x7f {
			t.Fatalf("Payload() = %q must be printable", payload)
		}
	}
}
