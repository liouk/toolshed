package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func (i *Importer) pollAndFinalize() error {
	if err := i.state.markUnknownUploads(); err != nil {
		return err
	}
	duplicateTagID := i.tags[i.config.Paperless.Duplicate]
	if !i.dryRun {
		pending, err := i.state.attachmentsByState("tag_pending", "paperless_success")
		if err != nil {
			return err
		}
		for _, item := range pending {
			if err := i.handleSuccess(item, duplicateTagID); err != nil {
				fmt.Fprintf(os.Stderr, "could not inspect/tag document %d: %v\n", item.DocumentID, err)
			}
		}
		if err := i.reconcileDuplicateTags(duplicateTagID); err != nil {
			return err
		}
	}

	active, err := i.state.attachmentsByState("uploading", "processing")
	if err != nil {
		return err
	}
	if len(active) > 0 {
		total := len(active)
		completed := 0
		start := time.Now()
		fmt.Println("\nPaperless processing")
		uploadWord := "uploads"
		if total == 1 {
			uploadWord = "upload"
		}
		fmt.Printf("Paperless is processing %d %s. Wait here, or press Ctrl-C and resume later.\n", total, uploadWord)
		fmt.Printf("  Progress: 0/%d complete; %d waiting.\n", total, total)
		for len(active) > 0 {
			for _, item := range active {
				ctx, cancel := context.WithTimeout(context.Background(), time.Duration(i.config.Runtime.HTTPTimeoutSeconds)*time.Second)
				task, err := i.paperless.task(ctx, item.TaskUUID)
				cancel()
				if err != nil {
					fmt.Fprintf(os.Stderr, "task status check failed for %s: %v\n", item.TaskUUID, err)
					continue
				}
				if task == nil {
					continue
				}
				status := strings.ToLower(task.Status)
				switch status {
				case "pending", "started":
					item.State = "processing"
					if err := i.state.setAttachment(item); err != nil {
						return err
					}
				case "success":
					docID := number(task.ResultData["document_id"])
					if docID == 0 && len(task.RelatedDocumentIDs) > 0 {
						docID = task.RelatedDocumentIDs[0]
					}
					if docID == 0 {
						docID = task.RelatedDocument
					}
					item.State, item.DocumentID, item.Error = "paperless_success", docID, ""
					if err := i.state.setAttachment(item); err != nil {
						return err
					}
					if err := i.inspectSuccess(item, duplicateTagID, i.dryRun); err != nil {
						fmt.Fprintf(os.Stderr, "could not inspect/tag document %d: %v\n", docID, err)
					}
				case "failure", "failed", "revoked":
					reason := i.taskReason(*task)
					duplicateOf := number(task.ResultData["duplicate_of"])
					if duplicateOf > 0 {
						item.State, item.DocumentID = "duplicate_skipped", duplicateOf
					} else {
						item.State = "failed"
					}
					item.Error = reason
					if err := i.state.setAttachment(item); err != nil {
						return err
					}
					if item.State == "duplicate_skipped" {
						fmt.Fprintf(os.Stderr, "  Duplicate skipped: %s (Paperless document #%d): %s\n", filepath.Base(item.Path), duplicateOf, reason)
					} else {
						fmt.Fprintf(os.Stderr, "  Failed: %s: %s\n", filepath.Base(item.Path), reason)
					}
				}
			}
			remaining, err := i.state.attachmentsByState("uploading", "processing")
			if err != nil {
				return err
			}
			nowCompleted := total - len(remaining)
			if nowCompleted > completed {
				completed = nowCompleted
				if len(remaining) == 0 {
					fmt.Printf("  Progress: %d/%d complete.\n", completed, total)
				} else {
					fmt.Printf("  Progress: %d/%d complete; %d waiting.\n", completed, total, len(remaining))
				}
			}
			if len(remaining) == 0 {
				break
			}
			if time.Since(start) >= time.Duration(i.config.Runtime.TaskTimeoutSeconds)*time.Second {
				fmt.Println("Polling timed out; active tasks are saved for the next run.")
				break
			}
			time.Sleep(time.Duration(i.config.Runtime.PollIntervalSeconds) * time.Second)
			active = remaining
		}
	}

	if i.dryRun {
		items, err := i.state.attachmentsByState("paperless_success", "tag_pending")
		if err != nil {
			return err
		}
		for _, item := range items {
			if err := i.inspectSuccess(item, duplicateTagID, true); err != nil {
				fmt.Fprintf(os.Stderr, "could not inspect document %d: %v\n", item.DocumentID, err)
			}
		}
		return nil
	}

	if err := i.finalizeEmailLabels(); err != nil {
		return err
	}
	return nil
}

func (i *Importer) reconcileDuplicateTags(tagID int64) error {
	items, err := i.state.attachmentsByState(stateImportedDuplicate)
	if err != nil {
		return err
	}
	if len(items) == 0 {
		return nil
	}
	if tagID == 0 {
		fmt.Fprintf(os.Stderr, "Paperless tag %q is unavailable; existing duplicate documents will be checked again next run.\n", i.config.Paperless.Duplicate)
		return nil
	}

	seen := make(map[int64]bool)
	for _, item := range items {
		if item.DocumentID == 0 || seen[item.DocumentID] {
			continue
		}
		seen[item.DocumentID] = true
		ctx, cancel := context.WithTimeout(context.Background(), time.Duration(i.config.Runtime.HTTPTimeoutSeconds)*time.Second)
		doc, err := i.paperless.document(ctx, item.DocumentID)
		if err == nil {
			err = i.paperless.addTag(ctx, doc, tagID)
		}
		cancel()
		if err != nil {
			fmt.Fprintf(os.Stderr, "could not apply duplicate tag to %s (doc #%d): %v\n", filepath.Base(item.Path), item.DocumentID, err)
			continue
		}
		if !hasTag(doc.Tags, tagID) {
			fmt.Printf("  Added duplicate tag: %s -> doc #%d\n", filepath.Base(item.Path), item.DocumentID)
		}
	}
	return nil
}

func hasTag(tags []int64, wanted int64) bool {
	for _, tag := range tags {
		if tag == wanted {
			return true
		}
	}
	return false
}

func (i *Importer) handleSuccess(item Attachment, duplicateTagID int64) error {
	return i.inspectSuccess(item, duplicateTagID, false)
}
func (i *Importer) inspectSuccess(item Attachment, duplicateTagID int64, dry bool) error {
	if item.DocumentID == 0 {
		item.State, item.Error = "failed", "successful task did not include a document ID"
		fmt.Fprintf(os.Stderr, "  Failed: %s: %s\n", filepath.Base(item.Path), item.Error)
		return i.state.setAttachment(item)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(i.config.Runtime.HTTPTimeoutSeconds)*time.Second)
	defer cancel()
	doc, err := i.paperless.document(ctx, item.DocumentID)
	if err != nil {
		item.State, item.Error = "tag_pending", err.Error()
		_ = i.state.setAttachment(item)
		fmt.Fprintf(os.Stderr, "  Paperless completed %s (document #%d), but document inspection failed: %v\n", filepath.Base(item.Path), item.DocumentID, err)
		return err
	}
	if len(doc.DuplicateDocuments) > 0 {
		ids := make([]int64, 0, len(doc.DuplicateDocuments))
		for _, duplicate := range doc.DuplicateDocuments {
			ids = append(ids, duplicate.ID)
		}
		encodedIDs, err := json.Marshal(ids)
		if err != nil {
			return err
		}
		item.DuplicateIDs = string(encodedIDs)
		if dry {
			if duplicateTagID == 0 {
				fmt.Printf("  Dry run: %s would import as document #%d; matched %s; duplicate tag omitted\n", filepath.Base(item.Path), doc.ID, item.DuplicateIDs)
			} else {
				fmt.Printf("  Dry run: %s would import as document #%d; matched %s; would add tag %q\n", filepath.Base(item.Path), doc.ID, item.DuplicateIDs, i.config.Paperless.Duplicate)
			}
			item.State = "paperless_success"
			return i.state.setAttachment(item)
		}
		if duplicateTagID == 0 {
			item.State = stateImportedDuplicate
			fmt.Printf("  Imported duplicate: %s -> document #%d; matched %s; duplicate tag omitted\n", filepath.Base(item.Path), doc.ID, item.DuplicateIDs)
		} else {
			if err := i.paperless.addTag(ctx, doc, duplicateTagID); err != nil {
				item.State, item.Error = "tag_pending", err.Error()
				_ = i.state.setAttachment(item)
				fmt.Fprintf(os.Stderr, "  Paperless completed %s (document #%d), but duplicate tagging failed: %v\n", filepath.Base(item.Path), doc.ID, err)
				return err
			}
			item.State = stateImportedDuplicate
			fmt.Printf("  Imported duplicate: %s -> document #%d; matched %s; added tag %q\n", filepath.Base(item.Path), doc.ID, item.DuplicateIDs, i.config.Paperless.Duplicate)
		}
	} else {
		item.State, item.DuplicateIDs = stateSuccess, ""
		fmt.Printf("  Imported: %s -> doc #%d\n", filepath.Base(item.Path), doc.ID)
	}
	item.Error = ""
	return i.state.setAttachment(item)
}
func (i *Importer) finalizeEmailLabels() error {
	ids, err := i.state.unlabeledEmails()
	if err != nil {
		return err
	}
	if len(ids) > 0 {
		fmt.Println("\nUpdating Gmail labels")
	}
	for _, id := range ids {
		items, err := i.state.attachmentsForEmail(id)
		if err != nil {
			return err
		}
		if len(items) == 0 {
			continue
		}
		ready := true
		for _, item := range items {
			if item.State == stateSuccess || item.State == stateImportedDuplicate {
				continue
			}
			if item.State == "coalesced" && hasCompletedFile(items, item) {
				continue
			}
			ready = false
			break
		}
		if !ready {
			continue
		}
		body := map[string]any{
			"addLabelIds":    []string{i.labels[i.config.Gmail.ImportedLabel]},
			"removeLabelIds": []string{i.labels[i.config.Gmail.SourceLabel]},
		}
		if _, err := gwsJSON("gmail", "users", "messages", "modify", map[string]any{"userId": "me", "id": id}, body); err != nil {
			_ = i.state.setEmailError(id, err.Error())
			fmt.Fprintf(os.Stderr, "  Could not update labels for message %s: %v\n", id, err)
			continue
		}
		if err := i.state.setLabelsDone(id); err != nil {
			return err
		}
		fmt.Printf("  Marked message %s as imported\n", id)
	}
	return nil
}

func hasCompletedFile(items []Attachment, alias Attachment) bool {
	for _, item := range items {
		if item.Path == alias.Path && item.SHA256 == alias.SHA256 &&
			(item.State == stateSuccess || item.State == stateImportedDuplicate) {
			return true
		}
	}
	return false
}

func (i *Importer) taskReason(task Task) string {
	for _, key := range []string{"reason", "error_message"} {
		if value, ok := task.ResultData[key].(string); ok && value != "" {
			return value
		}
	}
	if task.Result != "" {
		return task.Result
	}
	return task.Status
}
