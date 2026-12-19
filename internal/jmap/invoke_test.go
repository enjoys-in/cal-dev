package jmap

import (
	"context"
	"errors"
	"testing"
)

func TestInvokeUnknownMethodIsMethodError(t *testing.T) {
	h := &Handler{}
	_, err := h.Invoke(context.Background(), 1, 1, "me@example.com", "Nope/get", map[string]any{})
	var me *MethodError
	if !errors.As(err, &me) || me.Type != "unknownMethod" {
		t.Fatalf("err = %v, want unknownMethod MethodError", err)
	}
}

func TestInvokeAvailabilityDisabled(t *testing.T) {
	h := &Handler{} // no availability service
	_, err := h.Invoke(context.Background(), 1, 1, "", "Principal/getAvailability", map[string]any{"id": "x@y"})
	var me *MethodError
	if !errors.As(err, &me) || me.Type != "unknownMethod" || me.Description == "" {
		t.Fatalf("err = %v", err)
	}
}
