package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
)

const apiURL = "https://markdown.new/"

type request struct {
	URL          string `json:"url"`
	Method       string `json:"method,omitempty"`
	RetainImages bool   `json:"retain_images,omitempty"`
}

type response struct {
	Success    bool   `json:"success"`
	URL        string `json:"url"`
	Title      string `json:"title"`
	Content    string `json:"content"`
	Method     string `json:"method"`
	DurationMs int    `json:"duration_ms"`
	Tokens     int    `json:"tokens"`
}

// errNotJSON is returned by convert when the API responds 2xx with a body that
// is not valid JSON. The raw body is returned alongside so the caller can fall
// back to printing it verbatim (the API sometimes returns plain markdown).
var errNotJSON = errors.New("response is not JSON")

// normalizeURL prepends https:// when the input lacks an http(s) scheme, so
// users can type a bare host (e.g. "example.com").
func normalizeURL(raw string) string {
	if strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://") {
		return raw
	}
	return "https://" + raw
}

// convert posts req to the markdown API at endpoint using client and returns
// the decoded response along with the raw response body.
//
// Behavior:
//   - transport failure      -> non-nil error
//   - non-2xx status         -> non-nil error (rawBody carries the message)
//   - 2xx with non-JSON body -> errNotJSON, rawBody holds the payload
//   - 2xx with JSON body     -> decoded response, nil error (the caller
//     inspects response.Success to decide success vs. failure)
func convert(client *http.Client, endpoint string, req request) (response, []byte, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return response{}, nil, err
	}

	resp, err := client.Post(endpoint, "application/json", bytes.NewReader(body))
	if err != nil {
		return response{}, nil, err
	}
	defer resp.Body.Close()

	rawBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return response{}, nil, err
	}

	if resp.StatusCode != http.StatusOK {
		return response{}, rawBody, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(rawBody)))
	}

	var result response
	if err := json.Unmarshal(rawBody, &result); err != nil {
		// Not JSON — hand the raw body back so the caller can print it.
		return response{}, rawBody, errNotJSON
	}

	return result, rawBody, nil
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run parses args and drives a conversion, writing to out/errOut. It returns
// the process exit code so the logic stays testable (no os.Exit in the body).
func run(args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("getm", flag.ContinueOnError)
	fs.SetOutput(errOut)
	method := fs.String("method", "auto", "conversion method: auto, ai, or browser")
	images := fs.Bool("images", false, "retain images in output")
	jsonOut := fs.Bool("json", false, "output raw JSON response")
	fs.Usage = func() {
		fmt.Fprintf(errOut, "Usage: getm [flags] <url>\n\nFetch a URL and return it as clean Markdown.\nPowered by markdown.new (Cloudflare)\n\nFlags:\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return 1
	}

	if fs.NArg() < 1 {
		fs.Usage()
		return 1
	}

	req := request{
		URL:          normalizeURL(fs.Arg(0)),
		Method:       *method,
		RetainImages: *images,
	}

	result, rawBody, err := convert(http.DefaultClient, apiURL, req)
	if err != nil {
		if errors.Is(err, errNotJSON) {
			// Not JSON — print raw (might be plain markdown).
			if *jsonOut {
				fmt.Fprintln(out, string(rawBody))
			} else {
				fmt.Fprint(out, string(rawBody))
			}
			return 0
		}
		fmt.Fprintf(errOut, "error: %v\n", err)
		return 1
	}

	if *jsonOut {
		fmt.Fprintln(out, string(rawBody))
		return 0
	}

	if !result.Success {
		fmt.Fprintf(errOut, "error: conversion failed\n")
		return 1
	}

	fmt.Fprintln(out, result.Content)
	return 0
}
