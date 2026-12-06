package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/mail"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

type Importer struct {
	config         Config
	state          *State
	paperless      *Paperless
	labels         map[string]string
	tags           map[string]int64
	correspondents map[string]int64
	documentTypes  map[string]int64
	customFields   map[string]PaperlessCustomField
	dryRun         bool
	downDir        string
	limit          int
	uploadAttempts int
}

func (i *Importer) preflight() error {
	ctx := context.Background()
	correspondentNames, documentTypeNames := make([]string, 0), make([]string, 0)
	customFieldNames := make([]string, 0)
	tagNames := append(append([]string{}, i.config.Paperless.Tags...), i.config.Paperless.Duplicate)
	for _, rule := range i.config.Rules {
		tagNames = append(tagNames, rule.Tags...)
		if rule.Correspondent != "" {
			correspondentNames = append(correspondentNames, rule.Correspondent)
		}
		if rule.DocumentType != "" {
			documentTypeNames = append(documentTypeNames, rule.DocumentType)
		}
		for name := range rule.CustomFields {
			customFieldNames = append(customFieldNames, name)
		}
	}
	promptReader := bufio.NewReader(os.Stdin)
	var err error
	i.tags, err = i.resolveRuleTargets(ctx, promptReader, "tags/", "tag", uniqueStrings(tagNames))
	if err != nil {
		return err
	}
	i.correspondents, err = i.resolveRuleTargets(ctx, promptReader, "correspondents/", "correspondent", uniqueStrings(correspondentNames))
	if err != nil {
		return err
	}
	i.documentTypes, err = i.resolveRuleTargets(ctx, promptReader, "document_types/", "document type", uniqueStrings(documentTypeNames))
	if err != nil {
		return err
	}
	i.customFields = make(map[string]PaperlessCustomField)
	customFieldNames = uniqueStrings(customFieldNames)
	sort.Strings(customFieldNames)
	if len(customFieldNames) > 0 {
		fields, err := i.paperless.customFieldDefinitions(ctx)
		if err != nil {
			return err
		}
		for _, name := range customFieldNames {
			if field, ok := fields[name]; ok {
				i.customFields[name] = field
			} else {
				fmt.Fprintf(os.Stderr, "Warning: Paperless custom field %q does not exist; rules using it will skip it.\n", name)
			}
		}
		for _, rule := range i.config.Rules {
			for name, value := range rule.CustomFields {
				field, ok := i.customFields[name]
				if ok && field.DataType == "select" {
					if _, valid := customFieldSelectOptionID(field, value); !valid {
						fmt.Fprintf(os.Stderr, "Warning: Paperless custom field %q has no select option %q; rules using it will skip it.\n", name, fmt.Sprint(value))
					}
				}
			}
		}
	}
	out, err := gwsJSON("gmail", "users", "labels", "list", map[string]any{"userId": "me"}, nil)
	if err != nil {
		return err
	}
	var response GmailLabelResponse
	if err := json.Unmarshal(out, &response); err != nil {
		return fmt.Errorf("parse Gmail labels: %w", err)
	}
	i.labels = make(map[string]string)
	for _, label := range response.Labels {
		i.labels[label.Name] = label.ID
	}
	for _, name := range []string{i.config.Gmail.SourceLabel, i.config.Gmail.ImportedLabel} {
		if i.labels[name] == "" {
			return fmt.Errorf("Gmail label %q not found", name)
		}
	}
	return nil
}

func (i *Importer) resolveRuleTargets(ctx context.Context, reader *bufio.Reader, endpoint, objectType string, names []string) (map[string]int64, error) {
	resolved := make(map[string]int64, len(names))
	if len(names) == 0 {
		return resolved, nil
	}
	objects, err := i.paperless.namedObjects(ctx, endpoint)
	if err != nil {
		return nil, err
	}
	for _, name := range names {
		if id, ok := objects[name]; ok {
			resolved[name] = id
			continue
		}
		if i.dryRun {
			fmt.Printf("DRY RUN: Paperless %s %q is missing; this field will be skipped.\n", objectType, name)
			continue
		}
		fmt.Fprintf(os.Stderr, "Paperless %s %q does not exist. Create it? [y/N] ", objectType, name)
		answer, readErr := reader.ReadString('\n')
		fmt.Fprintln(os.Stderr)
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return nil, fmt.Errorf("read creation choice: %w", readErr)
		}
		if !strings.EqualFold(strings.TrimSpace(answer), "y") && !strings.EqualFold(strings.TrimSpace(answer), "yes") {
			fmt.Printf("Skipping missing %s %q; matching uploads will omit it.\n", objectType, name)
			continue
		}
		id, err := i.paperless.createNamedObject(ctx, endpoint, name)
		if err != nil {
			return nil, fmt.Errorf("create Paperless %s %q: %w", objectType, name, err)
		}
		resolved[name] = id
		fmt.Printf("Created Paperless %s %q.\n", objectType, name)
	}
	return resolved, nil
}
func (i *Importer) uploadStaged(retryRejected bool) error {
	candidates, err := i.state.uploadCandidates(retryRejected)
	if err != nil {
		return err
	}
	staged := make([]Attachment, 0, len(candidates))
	seenFiles := make(map[string]string)
	for _, item := range candidates {
		if item.State == "failed" && (!retryRejected || !isSafeRejectedUpload(item.Error)) {
			continue
		}
		digest, err := fileSHA256(item.Path)
		if err != nil {
			item.State = "failed"
			item.Error = "staged file is missing: " + err.Error()
			if err := i.state.setAttachment(item); err != nil {
				return err
			}
			fmt.Fprintf(os.Stderr, "staged file missing: %s\n", filepath.Base(item.Path))
			continue
		}
		if digest != item.SHA256 {
			item.State = "failed"
			item.Error = "staged file changed after download; review before retrying"
			if err := i.state.setAttachment(item); err != nil {
				return err
			}
			fmt.Fprintf(os.Stderr, "staged file changed; not uploading %s\n", filepath.Base(item.Path))
			continue
		}
		fileKey := item.MessageID + "\x00" + item.Path + "\x00" + item.SHA256
		if canonicalKey, exists := seenFiles[fileKey]; exists {
			if err := i.state.coalesceAttachment(item, canonicalKey); err != nil {
				return err
			}
			continue
		}
		seenFiles[fileKey] = item.Key
		staged = append(staged, item)
	}
	if len(staged) == 0 {
		return nil
	}

	fmt.Println("\nUpload to Paperless")
	for index, item := range staged {
		if i.limit > 0 && i.uploadAttempts >= i.limit {
			fmt.Printf("Upload limit %d reached; %d staged document(s) deferred for a later run.\n", i.limit, len(staged)-index)
			break
		}
		title, err := documentTitle(item.Sender, item.Subject)
		if err != nil {
			item.State, item.Error = "failed", err.Error()
			if err := i.state.setAttachment(item); err != nil {
				return err
			}
			fmt.Fprintf(os.Stderr, "could not title %s: %v\n", filepath.Base(item.Path), err)
			continue
		}
		var correspondentID, documentTypeID int64
		if rule := i.matchingRule(item.Sender); rule != nil {
			correspondentID = i.correspondents[rule.Correspondent]
			documentTypeID = i.documentTypes[rule.DocumentType]
		}
		_, tagIDs, _ := i.tagsFor(item.Sender)
		customFields, _, _ := i.customFieldsFor(item.Sender)
		if item.State == "failed" {
			fmt.Printf("  Retrying previous rejection: %s\n", filepath.Base(item.Path))
		}
		item.State = "uploading"
		item.Error = ""
		if err := i.state.setAttachment(item); err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Duration(i.config.Runtime.HTTPTimeoutSeconds)*time.Second)
		i.uploadAttempts++
		taskID, uploadErr := i.paperless.upload(ctx, item.Path, title, tagIDs, correspondentID, documentTypeID, customFields)
		cancel()
		if uploadErr != nil {
			var httpErr *PaperlessHTTPError
			if errors.As(uploadErr, &httpErr) && httpErr.StatusCode >= 400 && httpErr.StatusCode < 500 {
				item.State = "failed"
				item.Error = uploadErr.Error()
			} else {
				item.State = "uncertain"
				item.Error = "check Paperless before retrying: " + uploadErr.Error()
			}
			if err := i.state.setAttachment(item); err != nil {
				return err
			}
			fmt.Fprintf(os.Stderr, "upload %s for %s: %v\n", item.State, filepath.Base(item.Path), uploadErr)
			continue
		}
		item.State = "processing"
		item.TaskUUID = taskID
		if err := i.state.setAttachment(item); err != nil {
			return err
		}
		fmt.Printf("  Uploaded %s\n    Paperless task: %s\n", filepath.Base(item.Path), taskID)
	}
	return nil
}

func isSafeRejectedUpload(message string) bool {
	if !strings.Contains(message, "Paperless returned 400") {
		return false
	}
	return strings.Contains(message, "No file was submitted.") ||
		(strings.Contains(message, `"custom_fields"`) && strings.Contains(message, "Value must be an id of an element"))
}

func (i *Importer) printDryRunReport() error {
	items, err := i.state.staged()
	if err != nil {
		return err
	}
	planned := items
	if i.limit > 0 && len(planned) > i.limit {
		planned = planned[:i.limit]
	}
	fmt.Printf("\nDry-run upload report: %d PDFs ready; %d within this run's limit\n", len(items), len(planned))
	for _, item := range planned {
		title, titleErr := documentTitle(item.Sender, item.Subject)
		if titleErr != nil {
			fmt.Printf("  %s\n    Cannot upload: %v\n\n", filepath.Base(item.Path), titleErr)
			continue
		}
		tagNames, _, omittedTags := i.tagsFor(item.Sender)
		_, customFieldNames, omittedFields := i.customFieldsFor(item.Sender)
		fmt.Printf("  %s\n    Title: %q\n    Tags: %s\n", filepath.Base(item.Path), title, strings.Join(tagNames, ", "))
		if rule := i.matchingRule(item.Sender); rule != nil {
			if rule.Correspondent != "" {
				if _, ok := i.correspondents[rule.Correspondent]; ok {
					fmt.Printf("    Correspondent: %s\n", rule.Correspondent)
				} else {
					fmt.Printf("    Correspondent omitted (missing): %s\n", rule.Correspondent)
				}
			}
			if rule.DocumentType != "" {
				if _, ok := i.documentTypes[rule.DocumentType]; ok {
					fmt.Printf("    Document type: %s\n", rule.DocumentType)
				} else {
					fmt.Printf("    Document type omitted (missing): %s\n", rule.DocumentType)
				}
			}
		}
		if len(omittedTags) > 0 {
			fmt.Printf("    Tags omitted (missing): %s\n", strings.Join(omittedTags, ", "))
		}
		if len(customFieldNames) > 0 {
			fmt.Printf("    Custom fields: %s\n", strings.Join(customFieldNames, ", "))
		}
		if len(omittedFields) > 0 {
			fmt.Printf("    Custom fields omitted (missing): %s\n", strings.Join(omittedFields, ", "))
		}
		fmt.Println()
	}
	if deferred := len(items) - len(planned); deferred > 0 {
		fmt.Printf("%d staged document(s) would remain for a later run.\n", deferred)
	}
	fmt.Println("No Paperless upload was performed and no Gmail labels were changed.")
	return i.printSummary()
}
func (i *Importer) printSummary() error {
	counts, err := i.state.counts()
	if err != nil {
		return err
	}
	fmt.Println("\nImporter state (all tracked attachments)")
	var names []string
	for name := range counts {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		fmt.Printf("  %s: %d\n", attachmentStateLabel(name), counts[name])
	}
	emailsWithoutAttachments, err := i.state.emailsWithoutAttachments()
	if err != nil {
		return err
	}
	if len(emailsWithoutAttachments) > 0 {
		fmt.Println("\nEmails skipped (no PDF attachments found)")
		for _, email := range emailsWithoutAttachments {
			fmt.Printf("  %s (from %s; Gmail message %s)\n",
				email.Subject, email.Sender, email.MessageID)
		}
	}
	staged, err := i.state.attachmentsByState("staged")
	if err != nil {
		return err
	}
	if len(staged) > 0 {
		fmt.Println("\nWaiting to upload")
		for _, item := range staged {
			fmt.Printf("  %s\n", filepath.Base(item.Path))
		}
	}
	duplicates, err := i.state.attachmentsByState(stateImportedDuplicate)
	if err != nil {
		return err
	}
	if len(duplicates) > 0 {
		fmt.Println("\nImported documents Paperless marked as duplicates")
		for _, item := range duplicates {
			var ids []int64
			_ = json.Unmarshal([]byte(item.DuplicateIDs), &ids)
			if len(ids) == 0 {
				fmt.Printf("  %s -> doc #%d\n", filepath.Base(item.Path), item.DocumentID)
				continue
			}
			var matched []string
			for _, id := range ids {
				matched = append(matched, fmt.Sprintf("#%d", id))
			}
			fmt.Printf("  %s -> doc #%d; matched %s\n", filepath.Base(item.Path), item.DocumentID, strings.Join(matched, ", "))
		}
	}
	items, err := i.state.attachmentsByState("failed", "duplicate_skipped", "uncertain", "tag_pending")
	if err != nil {
		return err
	}
	if len(items) > 0 {
		fmt.Println("\nNeeds attention")
		for _, item := range items {
			fmt.Printf("  %s (%s): %s\n", filepath.Base(item.Path), attachmentStateLabel(item.State), item.Error)
		}
	}
	return nil
}

func attachmentStateLabel(state string) string {
	switch state {
	case "coalesced":
		return "Repeated attachment entries combined"
	case stateImportedDuplicate:
		return "Imported; Paperless found a duplicate match"
	case "staged":
		return "Downloaded; waiting to upload"
	case stateSuccess:
		return "Imported"
	case "processing":
		return "Processing in Paperless"
	case "uploading":
		return "Uploading"
	case "duplicate_skipped":
		return "Skipped as duplicate"
	case "tag_pending":
		return "Imported; duplicate tag pending"
	case "uncertain":
		return "Upload outcome uncertain"
	case "failed":
		return "Failed"
	default:
		return strings.ReplaceAll(state, "_", " ")
	}
}
func uniqueStrings(values []string) []string {
	seen := map[string]bool{}
	var result []string
	for _, value := range values {
		if value != "" && !seen[value] {
			seen[value] = true
			result = append(result, value)
		}
	}
	return result
}

func (i *Importer) tagsFor(sender string) (names []string, ids []int64, omitted []string) {
	configured := append([]string{}, i.config.Paperless.Tags...)
	if rule := i.matchingRule(sender); rule != nil {
		configured = append(configured, rule.Tags...)
	}
	for _, name := range uniqueStrings(configured) {
		if id, ok := i.tags[name]; ok {
			names = append(names, name)
			ids = append(ids, id)
		} else {
			omitted = append(omitted, name)
		}
	}
	return names, ids, omitted
}

func (i *Importer) customFieldsFor(sender string) (map[string]any, []string, []string) {
	fields := make(map[string]any)
	var included, omitted []string
	rule := i.matchingRule(sender)
	if rule == nil {
		return fields, included, omitted
	}
	names := make([]string, 0, len(rule.CustomFields))
	for name := range rule.CustomFields {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		field, ok := i.customFields[name]
		if !ok {
			omitted = append(omitted, name)
			continue
		}
		value := rule.CustomFields[name]
		if field.DataType == "select" {
			optionID, valid := customFieldSelectOptionID(field, value)
			if !valid {
				omitted = append(omitted, name)
				continue
			}
			value = optionID
		}
		fields[strconv.FormatInt(field.ID, 10)] = value
		included = append(included, fmt.Sprintf("%s=%v", name, rule.CustomFields[name]))
	}
	return fields, included, omitted
}

func customFieldSelectOptionID(field PaperlessCustomField, value any) (string, bool) {
	wanted := fmt.Sprint(value)
	for _, option := range field.ExtraData.SelectOptions {
		if option.Label == wanted || option.ID == wanted {
			return option.ID, true
		}
	}
	return "", false
}

func documentTitle(sender, subject string) (string, error) {
	address, err := senderAddress(sender)
	if err != nil {
		return "", err
	}
	if decoded, err := new(mime.WordDecoder).DecodeHeader(subject); err == nil {
		subject = decoded
	}
	subject = strings.TrimSpace(subject)
	if subject == "" {
		subject = "(no subject)"
	}
	return address + " - " + subject, nil
}

func senderAddress(sender string) (string, error) {
	address, err := mail.ParseAddress(sender)
	if err != nil || address.Address == "" {
		return "", fmt.Errorf("email sender %q is not a valid address", sender)
	}
	return address.Address, nil
}

func (i *Importer) matchingRule(sender string) *MatchingRule {
	parsed, err := mail.ParseAddress(sender)
	if err != nil || parsed.Address == "" {
		return nil
	}
	address := strings.ToLower(parsed.Address)
	name := strings.ToLower(parsed.Name)
	var best *MatchingRule
	bestCriteria, bestHasAddress, bestNameLength := -1, false, -1
	for j := range i.config.Rules {
		rule := &i.config.Rules[j]
		if rule.From != "" && address != rule.From {
			continue
		}
		if rule.FromNameContains != "" && !strings.Contains(name, strings.ToLower(rule.FromNameContains)) {
			continue
		}
		criteria := 0
		if rule.From != "" {
			criteria++
		}
		if rule.FromNameContains != "" {
			criteria++
		}
		nameLength := len([]rune(rule.FromNameContains))
		hasAddress := rule.From != ""
		if criteria > bestCriteria ||
			(criteria == bestCriteria && hasAddress && !bestHasAddress) ||
			(criteria == bestCriteria && hasAddress == bestHasAddress && nameLength > bestNameLength) {
			best = rule
			bestCriteria, bestHasAddress, bestNameLength = criteria, hasAddress, nameLength
		}
	}
	return best
}
func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}
func run(configPath string, dryRun bool, limit int) error {
	config, err := loadConfig(configPath)
	if err != nil {
		return err
	}
	downDir, err := expandPath(config.Storage.DownloadDir)
	if err != nil {
		return err
	}
	statePath, err := expandPath(config.State.Database)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(downDir, 0o700); err != nil {
		return fmt.Errorf("create download directory: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(statePath), 0o700); err != nil {
		return fmt.Errorf("create state directory: %w", err)
	}

	unlock, err := lockImporter(statePath + ".lock")
	if err != nil {
		return err
	}
	defer unlock()

	state, err := openState(statePath)
	if err != nil {
		return err
	}
	defer state.db.Close()

	client := newPaperless(config)
	imp := &Importer{
		config:    config,
		state:     state,
		paperless: client,
		dryRun:    dryRun,
		downDir:   downDir,
		limit:     limit,
	}
	fmt.Printf("Download folder: %s\n", downDir)
	if err := imp.preflight(); err != nil {
		return err
	}

	if dryRun {
		fmt.Println("\nDry run: no uploads, tag changes, or Gmail label changes will be made.")
	}
	if err := imp.pollAndFinalize(); err != nil {
		return err
	}
	active, err := state.hasActiveTasks()
	if err != nil {
		return err
	}
	if active {
		fmt.Println("Paperless tasks are still pending; skipping new downloads for this run.")
		return imp.printSummary()
	}

	if dryRun {
		if err := imp.discoverAndStage(); err != nil {
			return err
		}
		return imp.printDryRunReport()
	}

	if err := imp.uploadStaged(true); err != nil {
		return err
	}
	if err := imp.pollAndFinalize(); err != nil {
		return err
	}
	active, err = state.hasActiveTasks()
	if err != nil {
		return err
	}
	if active {
		fmt.Println("Paperless tasks are still pending; skipping new downloads for this run.")
		return imp.printSummary()
	}
	if err := imp.discoverAndStage(); err != nil {
		return err
	}
	if err := imp.uploadStaged(false); err != nil {
		return err
	}
	if err := imp.pollAndFinalize(); err != nil {
		return err
	}
	return imp.printSummary()
}
