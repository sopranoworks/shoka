package mcpclient

import (
	"strings"
	"testing"
)

func TestValidateEndpoint(t *testing.T) {
	for _, ok := range []string{"http://127.0.0.1:8081/mcp", "https://shoka.example.org/mcp", "http://host:8082", "http://[::1]:8081/mcp"} {
		if err := ValidateEndpoint(ok); err != nil {
			t.Errorf("%q refused: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "  ", "192.168.1.35:8082", "192.168.1.35:8082/mcp", "shoka.example.org/mcp", "localhost:8081", "ftp://host/mcp", "http:///mcp", "tcp://host:1"} {
		err := ValidateEndpoint(bad)
		if err == nil {
			t.Errorf("%q accepted", bad)
			continue
		}
		if strings.Contains(err.Error(), "client is closing") {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

func TestConnectRefusesAnEndpointWithoutASchemeBeforeDialling(t *testing.T) {
	_, err := Connect(t.Context(), "192.168.1.35:8082", "t")
	if err == nil || !strings.Contains(err.Error(), "http://") {
		t.Fatalf("got %v; it must say the endpoint needs http:// or https://", err)
	}
}

// "host:port" parses as a URL whose scheme is the host, so it used to be refused as a scheme
// nobody speaks ("uses \"localhost\""), which names the wrong problem. It says what is missing.
func TestAHostAndPortAloneIsSaidToLackAScheme(t *testing.T) {
	for _, bad := range []string{"localhost:8081", "192.168.1.35:8082", "shoka:8081/mcp"} {
		err := ValidateEndpoint(bad)
		if err == nil || !strings.Contains(err.Error(), "no http:// or https:// in front of it") {
			t.Errorf("%q: %v; it must say the scheme is missing", bad, err)
		}
	}
}
