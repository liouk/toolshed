# Gmail to Paperless importer

`paperless-import` is a Go CLI that imports PDF attachments from Gmail messages
carrying the configured source label. Applying that Gmail label opts a message
into import. `gws` handles Gmail access; the importer talks to Paperless-ngx's
REST API.

## Build and configure

1. Install Go 1.25 or newer and the `gws` CLI. Authenticate `gws` with access
   to read Gmail and modify message labels.
2. Copy `config.example.yaml` to
   `~/.config/toolshed/paperless-import/config.yaml`, then set the Paperless
   URL, Gmail labels, Paperless tags, and any sender rules:

   ```sh
   mkdir -p ~/.config/toolshed/paperless-import
   cp config.example.yaml ~/.config/toolshed/paperless-import/config.yaml
   ```

3. Set the Paperless API token in the configured environment variable. With
   the example config:

   ```sh
   export PAPERLESS_TOKEN='your-paperless-api-token'
   ```

4. Build the executable:

   ```sh
   go build -o paperless-import .
   ```

   To use the command from anywhere in your shell, point the existing
   `/usr/local/bin/paperless-import` link at this Go executable (run from this
   directory; `sudo` may be required):

   ```sh
   sudo ln -sf "$PWD/paperless-import" /usr/local/bin/paperless-import
   ```

5. Run a dry run first, then run the importer for real:

   ```sh
   ./paperless-import --dry-run
   ./paperless-import
   ./paperless-import --limit 10
   ```

Use `./paperless-import --help` for options. Pass `--config /path/to/config.yaml`
to load a different config file. Go downloads the modules in `go.mod` when you
build; the resulting executable does not need a Python environment. The `gws`
CLI remains a runtime dependency for Gmail access.

`--limit N` caps documents imported in this run; Gmail attachments are downloaded
only for the remaining slots. Previously staged uploads and retries count toward
the limit. Attachments beyond the limit stay in Gmail for the next run; files
already staged remain staged. `0` means unlimited. An email is labeled imported
only after all its PDFs have succeeded. Existing Paperless tasks are still
polled. With `--dry-run`, previously staged files count toward the limit and only
enough additional attachments are downloaded to fill the remaining slots.

Gmail labels must already exist. On a normal run, missing Paperless tags,
correspondents, and document types prompt for creation. Answering `n` skips only
that tag or metadata field and continues. Missing custom fields are warned about
and skipped; the importer never creates them. Dry runs never prompt or create
objects; they report missing targets and omit them from the preview.

Rules can match the sender email address exactly (`from`, ignoring case), a
case-insensitive substring of the sender display name (`from_name_contains`),
or both. When both are set, both must match. Rule tags are merged with
`paperless.tags`, with duplicates removed. Unmatched messages get only the
global tags and leave correspondent and document type to Paperless. For example:

```yaml
rules:
  - from: rechnung@notify.mymaid.ch
    correspondent: MyMaid
    document_type: Invoice
    tags:
      - mymaid
    custom_fields:
      Person: Ilias
  - from_name_contains: "Dello Preite"
    correspondent: Dello Preite
```

If multiple rules match, the rule with more matching criteria wins. Ties prefer
an exact sender address, then the longer display-name substring.

For Paperless Select custom fields, use the option label in the config. The
importer resolves it to the option ID required by the API. Other custom field
types are sent using the configured YAML value.

## Dry run

`--dry-run` downloads and stages new PDFs, resumes and reports any previously
submitted Paperless tasks, and lists the files and tags that would be uploaded.
It does not send document uploads, change Paperless tags, or modify Gmail labels.
Newly staged files remain ready for a later normal run. Since no Paperless task
is created for a simulated upload, the report can show `ready to upload`, but
cannot show a Paperless processing status for that file.

## Resume and duplicate handling

SQLite tracks each Gmail message and attachment, its downloaded path and SHA-256
hash, Paperless task UUID, document ID, and state. Each run resumes saved tasks
and staged files before discovering new mail. A timed-out or disconnected
upload is recorded as `uncertain` and is not automatically retried, because
Paperless may have accepted it without the importer receiving the task UUID.

Each uploaded document is titled `{sender email} - {email subject}`. Emails
without a subject use `(no subject)`.

After a Paperless task succeeds, the importer retrieves the created document.
If its `duplicate_documents` list is non-empty, the importer adds the configured
`duplicate` tag to the newly created document. The existing matching documents
are left unchanged.

The Gmail source label is removed and the imported label is added only after
every PDF attachment in that message has completed successfully. Failures and
duplicate-rejected tasks remain in the database and retain their source label
for review.

By default, downloaded PDFs are stored under
`~/.local/share/toolshed/paperless-import/downloads/`, and the SQLite database
is stored at
`~/.local/state/toolshed/paperless-import/import-state.sqlite3`. These follow
the XDG data/state layout and can be overridden in `config.yaml`. Keep both
locations between runs to preserve resume behavior.

The earlier `paperless-import.py` and `download_paperless_pdfs.py` scripts are
still present as Python references; the Go CLI is the current importer.
