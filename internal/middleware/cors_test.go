package middleware

import "testing"

func TestOriginSet(t *testing.T) {
	m := originSet(" https://a.example , ,https://b.example")
	if len(m) != 2 || !m["https://a.example"] || !m["https://b.example"] {
		t.Fatalf("originSet = %v", m)
	}
	if len(originSet("")) != 0 {
		t.Fatal("empty list must allow nothing")
	}
}
