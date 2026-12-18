package extract

import (
	"errors"
	"strings"
	"testing"
)

func TestReadErrorHidesTextKeepsChain(t *testing.T) {
	boom := errors.New("secret-token-123 in response body")
	err := readError(boom)
	if strings.Contains(err.Error(), "secret-token-123") {
		t.Fatalf("error text leaked: %q", err.Error())
	}
	if !errors.Is(err, boom) {
		t.Fatal("errors.Is lost the reader error")
	}
}
