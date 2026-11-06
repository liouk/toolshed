package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

type GmailHeader struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type GmailBody struct {
	AttachmentID string `json:"attachmentId"`
	Data         string `json:"data"`
}

type GmailPart struct {
	PartID   string        `json:"partId"`
	Filename string        `json:"filename"`
	Body     GmailBody     `json:"body"`
	Headers  []GmailHeader `json:"headers"`
	Parts    []GmailPart   `json:"parts"`
}

type GmailMessage struct {
	ID           string    `json:"id"`
	InternalDate string    `json:"internalDate"`
	Payload      GmailPart `json:"payload"`
}

type GmailStub struct {
	ID string `json:"id"`
}

type GmailAttachmentResponse struct {
	Data string `json:"data"`
}

type GmailLabel struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type GmailLabelResponse struct {
	Labels []GmailLabel `json:"labels"`
}

func gwsJSON(values ...any) ([]byte, error) {
	if len(values) < 3 {
		return nil, errors.New("gws command requires method, params, and body arguments")
	}
	command := make([]string, 0, len(values)-2)
	for _, value := range values[:len(values)-2] {
		part, ok := value.(string)
		if !ok {
			return nil, errors.New("gws method path must contain only strings")
		}
		command = append(command, part)
	}
	params, ok := values[len(values)-2].(map[string]any)
	if !ok {
		return nil, errors.New("gws params must be a JSON object")
	}
	body, _ := values[len(values)-1].(map[string]any)
	args := append([]string{}, command...)
	paramsJSON, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	args = append(args, "--params", string(paramsJSON))
	if body != nil {
		bodyJSON, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		args = append(args, "--json", string(bodyJSON))
	}
	return gws(args...)
}

func gws(args ...string) ([]byte, error) {
	cmd := exec.Command("gws", args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("gws %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}

func jsonString(value any) string {
	data, _ := json.Marshal(value)
	return string(data)
}
