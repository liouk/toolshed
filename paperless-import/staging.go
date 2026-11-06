package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

var unsafeName = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

func (i *Importer) discoverAndStage() error {
	fmt.Println("\nDownload from Gmail")
	remaining := -1
	if i.limit > 0 {
		used := i.uploadAttempts
		if i.dryRun {
			staged, err := i.state.staged()
			if err != nil {
				return err
			}
			used += len(staged)
		}
		remaining = i.limit - used
		if remaining <= 0 {
			fmt.Printf("Upload limit %d reached; no additional PDFs downloaded.\n", i.limit)
			return nil
		}
	}
	query := fmt.Sprintf(`label:"%s" filename:pdf`, i.config.Gmail.SourceLabel)
	out, err := gws("gmail", "users", "messages", "list", "--params", jsonString(map[string]any{"userId": "me", "q": query}),
		"--page-all", "--page-limit", strconv.Itoa(i.config.Gmail.PageLimit))
	if err != nil {
		return err
	}
	var stubs []GmailStub
	scanner := bufio.NewScanner(bytes.NewReader(out))
	scanner.Buffer(make([]byte, 64*1024), 8*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var page struct {
			Messages []GmailStub `json:"messages"`
		}
		if err := json.Unmarshal([]byte(line), &page); err != nil {
			return fmt.Errorf("parse gws message-list page: %w", err)
		}
		stubs = append(stubs, page.Messages...)
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	newFiles := 0
	for _, stub := range stubs {
		if remaining >= 0 && newFiles >= remaining {
			break
		}
		out, err := gwsJSON("gmail", "users", "messages", "get", map[string]any{"userId": "me", "id": stub.ID, "format": "full"}, nil)
		if err != nil {
			_ = i.state.setEmailError(stub.ID, err.Error())
			fmt.Fprintf(os.Stderr, "could not fetch Gmail message %s: %v\n", stub.ID, err)
			continue
		}
		var message GmailMessage
		if err := json.Unmarshal(out, &message); err != nil {
			fmt.Fprintf(os.Stderr, "could not parse Gmail message %s: %v\n", stub.ID, err)
			continue
		}
		count, err := i.stageMessage(message, remaining-newFiles)
		newFiles += count
		if err != nil {
			_ = i.state.setEmailError(stub.ID, err.Error())
			fmt.Fprintf(os.Stderr, "could not stage Gmail message %s: %v\n", stub.ID, err)
			continue
		}
	}
	fmt.Printf("Found %d labeled emails; downloaded %d PDFs", len(stubs), newFiles)
	if remaining >= 0 && newFiles >= remaining {
		fmt.Printf(" (limit %d reached)", i.limit)
	}
	fmt.Println(".")
	return nil
}

// stageMessage downloads at most limit PDFs; a negative limit means unlimited.
func (i *Importer) stageMessage(message GmailMessage, limit int) (int, error) {
	e := Email{MessageID: message.ID}
	for _, header := range message.Payload.Headers {
		switch strings.ToLower(header.Name) {
		case "subject":
			e.Subject = header.Value
		case "from":
			e.Sender = header.Value
		case "date":
			e.Date = header.Value
		}
	}
	if err := i.state.upsertEmail(e); err != nil {
		return 0, err
	}
	count := 0
	pdfIndex := 0
	nameCounts := make(map[string]int)
	var walk func(GmailPart) error
	walk = func(part GmailPart) error {
		if limit >= 0 && count >= limit {
			return nil
		}
		if strings.HasSuffix(strings.ToLower(part.Filename), ".pdf") {
			pdfIndex++
			name := safeName(filepath.Base(part.Filename), "attachment.pdf")
			nameCounts[name]++
			key := attachmentKey(part, pdfIndex)
			existing, found, err := i.state.getAttachment(message.ID, key)
			if err != nil {
				return err
			}
			if found {
				_, statErr := os.Stat(existing.Path)
				if statErr == nil || existing.State != "staged" {
					return walkChildren(part, walk)
				}
			}
			content, err := i.partBytes(message.ID, part)
			if err != nil {
				return err
			}
			count++
			dest := filepath.Join(i.downDir, stagedFilename(message.ID, name, nameCounts[name]))
			if err := os.WriteFile(dest, content, 0o600); err != nil {
				return err
			}
			digest := sha256Hex(content)
			_, err = i.state.upsertAttachment(Attachment{MessageID: message.ID, Key: key, Name: part.Filename, Path: dest, SHA256: digest})
			if err != nil {
				return err
			}
			fmt.Printf("  %s\n", filepath.Base(dest))
		}
		return walkChildren(part, walk)
	}
	if err := walk(message.Payload); err != nil {
		return count, err
	}
	return count, nil
}

func walkChildren(part GmailPart, walk func(GmailPart) error) error {
	for _, child := range part.Parts {
		if err := walk(child); err != nil {
			return err
		}
	}
	return nil
}

func attachmentKey(part GmailPart, fallbackIndex int) string {
	if part.Body.AttachmentID != "" {
		return "att:" + part.Body.AttachmentID
	}
	if part.PartID != "" {
		return "part:" + part.PartID
	}
	return fmt.Sprintf("file:%d:%s", fallbackIndex, part.Filename)
}

func (i *Importer) partBytes(messageID string, part GmailPart) ([]byte, error) {
	data := part.Body.Data
	if part.Body.AttachmentID != "" {
		out, err := gwsJSON("gmail", "users", "messages", "attachments", "get",
			map[string]any{"userId": "me", "messageId": messageID, "id": part.Body.AttachmentID}, nil)
		if err != nil {
			return nil, err
		}
		var response GmailAttachmentResponse
		if err := json.Unmarshal(out, &response); err != nil {
			return nil, err
		}
		data = response.Data
	}
	if data == "" {
		return nil, fmt.Errorf("PDF attachment %q has no body data", part.Filename)
	}
	decoded, err := base64.RawURLEncoding.DecodeString(data)
	if err == nil {
		return decoded, nil
	}
	decoded, err = base64.URLEncoding.DecodeString(data)
	if err == nil {
		return decoded, nil
	}
	padding := strings.Repeat("=", (4-len(data)%4)%4)
	return base64.URLEncoding.DecodeString(data + padding)
}

func safeName(value, fallback string) string {
	name := unsafeName.ReplaceAllString(value, "_")
	name = strings.Trim(name, "._")
	if name == "" {
		return fallback
	}
	return name
}

func stagedFilename(messageID, name string, duplicateIndex int) string {
	prefix := safeName(messageID, "message") + "_"
	if duplicateIndex > 1 {
		prefix += fmt.Sprintf("%d_", duplicateIndex)
	}
	maxNameBytes := 255 - len(prefix)
	if len(name) > maxNameBytes {
		ext := filepath.Ext(name)
		if len(ext) >= maxNameBytes {
			name = name[:maxNameBytes]
		} else {
			base := strings.TrimSuffix(name, ext)
			name = base[:maxNameBytes-len(ext)] + ext
		}
	}
	return prefix + name
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return fmt.Sprintf("%x", sum)
}
