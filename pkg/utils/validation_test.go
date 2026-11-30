package utils

import "testing"

func TestIsValidEmail(t *testing.T) {
	valid := []string{"customer@example.com", "first.last+orders@sub.example.co.in"}
	invalid := []string{"", "customer", "@example.com", "customer@localhost", " customer@example.com", "customer@example.com "}
	for _, value := range valid {
		if !IsValidEmail(value) {
			t.Errorf("expected valid email %q", value)
		}
	}
	for _, value := range invalid {
		if IsValidEmail(value) {
			t.Errorf("expected invalid email %q", value)
		}
	}
}
