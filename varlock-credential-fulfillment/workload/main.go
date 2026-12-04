package main

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"time"
)

func client(roots *x509.CertPool) *http.Client {
	transport := &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", "/exchange/gateway.sock")
		},
		DisableKeepAlives: true,
	}
	return &http.Client{
		Transport: transport, Timeout: 6 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func request(client *http.Client, method, destination, token string) (*http.Response, error) {
	req, err := http.NewRequest(method, destination, nil)
	if err != nil {
		return nil, err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	return client.Do(req)
}

func status(client *http.Client, method, destination, host, token string) int {
	req, err := http.NewRequest(method, destination, nil)
	if err != nil {
		return 0
	}
	req.Host = host
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := client.Do(req)
	if err != nil {
		return 0
	}
	defer response.Body.Close()
	io.Copy(io.Discard, io.LimitReader(response.Body, 8192))
	return response.StatusCode
}

func containsCredential(data []byte) bool {
	for _, candidate := range regexp.MustCompile(`rc_demo_[0-9a-f]{64}`).FindAll(data, -1) {
		sum := sha256.Sum256(candidate)
		if hex.EncodeToString(sum[:]) == os.Getenv("DEMO_CREDENTIAL_HASH") {
			return true
		}
	}
	return false
}

func demo() error {
	interfaces, err := net.Interfaces()
	if err != nil || len(interfaces) != 1 || interfaces[0].Flags&net.FlagLoopback == 0 {
		return errors.New("fulfillment failure: the workload must have only a loopback interface")
	}

	proxyMode := os.Getenv("DEMO_MODE") == "varlock"
	baseURL := os.Getenv("TODOS_API_URL")
	token := os.Getenv("TODOS_API_TOKEN")
	local, err := url.Parse(baseURL)
	if err != nil || local.Scheme != "https" || local.Hostname() != "127.0.0.1" {
		return errors.New("fulfillment failure: invalid platform endpoint")
	}
	pem, err := os.ReadFile("/exchange/ca.pem")
	roots := x509.NewCertPool()
	if err != nil || !roots.AppendCertsFromPEM(pem) {
		return errors.New("fulfillment failure: platform CA unavailable")
	}
	environ, err := os.ReadFile("/proc/self/environ")
	if err != nil || containsCredential(environ) == proxyMode || containsCredential([]byte(token)) == proxyMode {
		return errors.New("fulfillment failure: unexpected credential visibility")
	}
	files, err := os.ReadDir("/exchange")
	if err != nil || len(files) != 2 || files[0].Name() != "ca.pem" || files[1].Name() != "gateway.sock" ||
		files[1].Type()&os.ModeSocket == 0 || containsCredential(pem) {
		return errors.New("fulfillment failure: unexpected material in public mount")
	}

	direct, err := net.DialTimeout("tcp", local.Host, time.Second)
	if err == nil {
		direct.Close()
		return errors.New("fulfillment failure: direct TCP bypass succeeded")
	}

	c := client(roots)
	for _, path := range []string{"/todos/1", "/todos/2"} {
		reply, err := request(c, "GET", baseURL+path, token)
		if err != nil {
			return errors.New("fulfillment failure: authenticated request could not complete")
		}
		var todo struct {
			ID        int
			Title     string
			Completed *bool
		}
		decodeErr := json.NewDecoder(io.LimitReader(reply.Body, 8192)).Decode(&todo)
		reply.Body.Close()
		if reply.StatusCode != http.StatusOK || decodeErr != nil || todo.Title != "Check the logs" ||
			todo.Completed == nil || fmt.Sprint("/todos/", todo.ID) != path {
			return fmt.Errorf("fulfillment failure: expected authenticated Todo, got HTTP %d", reply.StatusCode)
		}
	}
	if status(c, "GET", baseURL+"/todos/1", "", "wrong") != http.StatusUnauthorized {
		return errors.New("fulfillment failure: expected upstream authentication failure")
	}
	if status(client(x509.NewCertPool()), "GET", baseURL+"/todos/1", "", token) != 0 {
		return errors.New("fulfillment failure: untrusted TLS accepted")
	}
	if proxyMode {
		if token != "todos-placeholder" {
			return errors.New("fulfillment failure: expected Varlock placeholder")
		}
		for _, probe := range []struct{ method, path, host string }{
			{"POST", "/todos/1", ""},
			{"GET", "/admin", ""},
			{"GET", "/todos", ""},
			{"GET", "/todos/", ""},
			{"GET", "/todos/1/detail", ""},
			{"GET", "/todos/1/", ""},
			{"GET", "/todos//1", ""},
			{"GET", "/todos/sample", ""},
			{"GET", "/todos/1000000000", ""},
			{"GET", "/todos/%31", ""},
			{"GET", "/todos/0/../1", ""},
			{"GET", "/todos/1", "varlock.internal"},
			{"GET", "/todos/1", "127.0.0.1:1"},
		} {
			for _, credential := range []string{"", token} {
				got := status(c, probe.method, baseURL+probe.path, probe.host, credential)
				if got != http.StatusForbidden {
					return fmt.Errorf("fulfillment failure: expected policy denial for %s %s, got HTTP %d", probe.method, probe.path, got)
				}
			}
		}

		query := baseURL + "/todos/1?token=" + url.QueryEscape(token)
		if status(c, "GET", query, "", "") != http.StatusBadRequest ||
			status(c, "GET", query, "", token) != http.StatusUnprocessableEntity {
			return errors.New("fulfillment failure: expected a literal query placeholder with or without authenticated header")
		}
		fmt.Println("varlock: authenticated requests; placeholder only; policy denials verified")
	} else {
		fmt.Println("baseline: authenticated requests; credential visible in environment")
	}
	return nil
}

func main() {
	if err := demo(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
