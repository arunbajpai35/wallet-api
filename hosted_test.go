package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	hostedWalletURL = "https://wallet-api-110t.onrender.com"
	warmSamples     = 20
	metricsStart    = "<!-- hosted-metrics:start -->"
	metricsEnd      = "<!-- hosted-metrics:end -->"
)

func TestHostedWallet(t *testing.T) {
	base := strings.TrimSuffix(os.Getenv("WALLET_TEST_URL"), "/")
	if base == "" {
		t.Skip("set WALLET_TEST_URL to exercise a running wallet through HTTP")
	}
	target, err := url.Parse(base)
	if err != nil || target.Host == "" || target.User != nil || target.Path != "" || target.RawQuery != "" ||
		target.Fragment != "" || (target.Scheme != "http" && target.Scheme != "https") {
		t.Fatal("WALLET_TEST_URL must be an HTTP or HTTPS origin")
	}
	updateReadme := os.Getenv("WALLET_UPDATE_README") == "1"
	if updateReadme {
		if base != hostedWalletURL {
			t.Fatal("README measurements must come from the public wallet demo")
		}
		// Exclude filtered runs, which may silently skip a correctness subtest.
		if flag.Lookup("test.run").Value.String() != "^TestHostedWallet$" || flag.Lookup("test.skip").Value.String() != "" {
			t.Fatal("README updates require -run '^TestHostedWallet$' with no -skip filter")
		}
	}

	client := &http.Client{
		Timeout: 90 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	defer client.CloseIdleConnections()
	handler := remoteWallet(client, base)
	started := time.Now().UTC()
	health := measureEndpoint(t, "GET /health", func(int) {
		response := call(handler, "GET", "/health", "")
		expectResponse(t, response, 200, "")
		var status struct{ Status string }
		if err := json.Unmarshal(response.Body.Bytes(), &status); err != nil || status.Status != "ok" {
			t.Fatalf("unexpected health response %s", response.Body)
		}
	})

	var sender, receiver string
	accounts := measureEndpoint(t, "POST /accounts", func(i int) {
		id := create(t, handler)
		switch i {
		case 0:
			sender = id
		case 1:
			receiver = id
		}
	})
	balance := measureEndpoint(t, "GET /accounts/{id}/balance", func(int) {
		requireBalance(t, handler, sender, 0)
	})
	depositKeys, transferKeys := make([]string, warmSamples+1), make([]string, warmSamples+1)
	for i := range depositKeys {
		depositKeys[i], transferKeys[i] = newKey(t), newKey(t)
	}
	deposits := measureEndpoint(t, "POST /accounts/{id}/deposits", func(i int) {
		expectResponse(t, deposit(handler, sender, depositKeys[i], 2), 200, "")
	})
	transfers := measureEndpoint(t, "POST /transfers", func(i int) {
		expectResponse(t, call(handler, "POST", "/transfers", transferJSON(sender, receiver, 1), transferKeys[i]), 200, "")
	})
	requireBalance(t, handler, sender, warmSamples+1)
	requireBalance(t, handler, receiver, warmSamples+1)

	t.Run("validation", func(t *testing.T) { checkHTTPValidation(t, handler) })
	t.Run("routing_and_media_type", func(t *testing.T) { checkHTTPRoutingAndMediaType(t, handler) })
	t.Run("balances_and_concurrency", func(t *testing.T) { checkWalletHTTP(t, handler, 4, 4) })
	if os.Getenv("WALLET_TEST_CEILING") == "1" {
		t.Run("balance_ceiling", func(t *testing.T) { checkWalletCeiling(t, handler) })
	}
	if t.Failed() {
		return
	}

	var report strings.Builder
	fmt.Fprintf(&report, "Measured %s UTC against %s. A single Go client reused connections and read each response body fully. Each endpoint used one initial observation plus %d warm sequential requests. p50 and p95 use nearest rank. Timings include network round trips and any connection setup. Health ran first. The service's idle state was unknown.\n\n",
		started.Format("2006-01-02 15:04"), base, warmSamples)
	fmt.Fprintln(&report, "| Endpoint | First observed | Warm p50 | Warm p95 |")
	fmt.Fprintln(&report, "| --- | ---: | ---: | ---: |")
	for _, result := range []endpointTiming{health, accounts, balance, deposits, transfers} {
		fmt.Fprintf(&report, "| `%s` | %s | %s | %s |\n", result.name, milliseconds(result.first), milliseconds(result.p50), milliseconds(result.p95))
	}
	t.Logf("\n%s", report.String())
	if updateReadme {
		writeHostedMetrics(t, report.String())
	}
}

// Reuse the handler tests through real HTTP, keeping the response format their
// assertions already inspect. Transport failures appear as failed assertions.
func remoteWallet(client *http.Client, base string) http.HandlerFunc {
	return func(w http.ResponseWriter, incoming *http.Request) {
		request, err := http.NewRequestWithContext(incoming.Context(), incoming.Method, base+incoming.URL.RequestURI(), incoming.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		request.Header = incoming.Header.Clone()
		request.ContentLength = incoming.ContentLength
		response, err := client.Do(request)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		for name, values := range response.Header {
			w.Header()[name] = values
		}
		w.WriteHeader(response.StatusCode)
		_, _ = w.Write(body)
	}
}

type endpointTiming struct {
	name            string
	first, p50, p95 time.Duration
}

func measureEndpoint(t *testing.T, name string, run func(int)) endpointTiming {
	t.Helper()
	start := time.Now()
	run(0)
	first := time.Since(start)
	warm := make([]time.Duration, warmSamples)
	for i := range warm {
		start := time.Now()
		run(i + 1)
		warm[i] = time.Since(start)
	}
	slices.Sort(warm)
	return endpointTiming{name, first, warm[(50*len(warm)+99)/100-1], warm[(95*len(warm)+99)/100-1]}
}

func milliseconds(duration time.Duration) string {
	return fmt.Sprintf("%.1f ms", float64(duration)/float64(time.Millisecond))
}

func writeHostedMetrics(t *testing.T, report string) {
	t.Helper()
	readme, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	head, tail, foundStart := strings.Cut(string(readme), metricsStart)
	previous, footer, foundEnd := strings.Cut(tail, metricsEnd)
	if !foundStart || !foundEnd || strings.Contains(head, metricsEnd) ||
		strings.Contains(previous, metricsStart) || strings.Contains(footer, metricsStart) || strings.Contains(footer, metricsEnd) {
		t.Fatal("README hosted metrics markers are missing or ambiguous")
	}
	next := head + metricsStart + "\n\n" + report + "\n" + metricsEnd + footer
	file, err := os.CreateTemp(".", ".hosted-metrics-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(file.Name())
	defer file.Close()
	if _, err := file.WriteString(next); err != nil {
		t.Fatal(err)
	}
	if err := file.Chmod(0644); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(file.Name(), "README.md"); err != nil {
		t.Fatal(err)
	}
}
