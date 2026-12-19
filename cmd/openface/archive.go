package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/openface-ai/openface/pkg/catalog"
)

type archiveSubmitOptions struct {
	APIURL          string
	RepoID          string
	RepoType        string
	Revision        string
	SubmittedBy     string
	Wait            bool
	AsJSON          bool
	Timeout         time.Duration
	InitialInterval time.Duration
	MaxInterval     time.Duration
	HTTPClient      *http.Client
	Out             io.Writer
}

func cmdArchive(args []string) error {
	fs := flag.NewFlagSet("archive", flag.ExitOnError)
	var apiURL string
	fs.StringVar(&apiURL, "api", "https://openface.co", "OpenFace catalog API URL")
	fs.StringVar(&apiURL, "catalog", "https://openface.co", "Alias for --api")
	repoID := fs.String("repo", "", "Hugging Face repository ID (e.g. Qwen/Qwen3-0.6B-FP8)")
	repoType := fs.String("type", "model", "Repository type: model or dataset")
	var revision string
	fs.StringVar(&revision, "revision", "", "Optional branch or 40-char commit SHA (defaults to main on server)")
	fs.StringVar(&revision, "rev", "", "Alias for --revision")
	submittedBy := fs.String("submitted-by", "openface-cli", "Optional submitter label")
	wait := fs.Bool("wait", false, "Poll archive job status until indexing completes or fails")
	asJSON := fs.Bool("json", false, "Output job status as JSON")
	timeout := fs.Duration("timeout", 0, "Optional maximum time to wait when --wait is set (0 = until Ctrl+C)")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return err
	}

	target := strings.TrimSpace(*repoID)
	if target == "" && fs.NArg() > 0 {
		target = strings.TrimSpace(fs.Arg(0))
	}
	if target == "" {
		return fmt.Errorf("usage: openface archive <org/repo> [--type model|dataset] [--revision <sha>] [--wait] [--json]")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	_, err := runArchiveSubmission(ctx, archiveSubmitOptions{
		APIURL:      apiURL,
		RepoID:      target,
		RepoType:    *repoType,
		Revision:    revision,
		SubmittedBy: *submittedBy,
		Wait:        *wait,
		AsJSON:      *asJSON,
		Timeout:     *timeout,
		Out:         os.Stdout,
	})
	return err
}

func runArchiveSubmission(ctx context.Context, opts archiveSubmitOptions) (*catalog.ArchiveJob, error) {
	out := opts.Out
	if out == nil {
		out = os.Stdout
	}

	repoType := strings.ToLower(strings.TrimSpace(opts.RepoType))
	if repoType == "" {
		repoType = "model"
	}
	if repoType != "model" && repoType != "dataset" {
		return nil, fmt.Errorf("invalid --type %q (expected model or dataset)", opts.RepoType)
	}
	repoID := strings.TrimSpace(opts.RepoID)
	if err := validateRepoID(repoID); err != nil {
		return nil, err
	}
	apiBase := strings.TrimRight(strings.TrimSpace(opts.APIURL), "/")
	if apiBase == "" {
		apiBase = "https://openface.co"
	}
	if !strings.HasPrefix(apiBase, "http://") && !strings.HasPrefix(apiBase, "https://") {
		return nil, fmt.Errorf("invalid --api URL %q (expected http:// or https://)", opts.APIURL)
	}
	subBy := strings.TrimSpace(opts.SubmittedBy)
	if subBy == "" {
		subBy = "openface-cli"
	}

	client := opts.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}

	if opts.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, opts.Timeout)
		defer cancel()
	}

	reqBody, err := json.Marshal(map[string]string{
		"repo_type":    repoType,
		"repo_id":      repoID,
		"revision":     strings.TrimSpace(opts.Revision),
		"submitted_by": subBy,
	})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, apiBase+"/api/v1/archive/jobs", bytes.NewReader(reqBody))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("submit archive job to %s: %w", apiBase, err)
	}
	rawResp, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()
	if readErr != nil {
		return nil, fmt.Errorf("read archive submission response: %w", readErr)
	}
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		var errBody struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(rawResp, &errBody) == nil && errBody.Error != "" {
			return nil, fmt.Errorf("archive submission rejected (HTTP %d): %s", resp.StatusCode, errBody.Error)
		}
		return nil, fmt.Errorf("archive submission failed (HTTP %d): %s", resp.StatusCode, strings.TrimSpace(string(rawResp)))
	}

	var job catalog.ArchiveJob
	if err := json.Unmarshal(rawResp, &job); err != nil {
		return nil, fmt.Errorf("decode archive job response: %w", err)
	}
	if strings.TrimSpace(job.ID) == "" {
		return nil, fmt.Errorf("decode archive job response: server returned empty job ID")
	}
	effType := strings.ToLower(strings.TrimSpace(job.RepoType))
	if effType == "" {
		effType = repoType
		job.RepoType = repoType
	}
	if strings.TrimSpace(job.RepoID) == "" {
		job.RepoID = repoID
	}
	trackTypeFlag := ""
	if effType == "dataset" {
		trackTypeFlag = "--type dataset "
	}
	if !opts.Wait {
		if opts.AsJSON {
			enc := json.NewEncoder(out)
			enc.SetIndent("", "  ")
			return &job, enc.Encode(job)
		}
		fmt.Fprintf(out, "[OK] Archive job submitted: id=%s repo=%s/%s status=%s\n", job.ID, job.RepoType, job.RepoID, job.Status)
		if job.Revision != "" {
			fmt.Fprintf(out, "     Revision : %s\n", job.Revision)
		}
		fmt.Fprintf(out, "     Track    : openface archive %s--wait %s\n", trackTypeFlag, job.RepoID)
		return &job, nil
	}

	if !opts.AsJSON {
		fmt.Fprintf(out, "[openface] archive job %s (%s/%s) submitted (status=%s); waiting for witness worker...\n",
			job.ID, job.RepoType, job.RepoID, job.Status)
	}

	backoff := opts.InitialInterval
	if backoff <= 0 {
		backoff = 2 * time.Second
	}
	maxBackoff := opts.MaxInterval
	if maxBackoff <= 0 {
		maxBackoff = 15 * time.Second
	}

	const maxConsecutiveMisses = 5
	consecutiveMisses := 0
	lastStatus := job.Status
	curJob := job
	for {
		st := strings.ToLower(strings.TrimSpace(curJob.Status))
		if st == "completed" || st == "done" || st == "succeeded" {
			if opts.AsJSON {
				enc := json.NewEncoder(out)
				enc.SetIndent("", "  ")
				return &curJob, enc.Encode(curJob)
			}
			fmt.Fprintf(out, "[OK] Archive job %s completed for %s/%s!\n", curJob.ID, curJob.RepoType, curJob.RepoID)
			return &curJob, nil
		}
		if st == "failed" || st == "error" {
			if opts.AsJSON {
				enc := json.NewEncoder(out)
				enc.SetIndent("", "  ")
				_ = enc.Encode(curJob)
			}
			if strings.TrimSpace(curJob.Error) != "" {
				return &curJob, fmt.Errorf("archive job %s failed: %s", curJob.ID, curJob.Error)
			}
			return &curJob, fmt.Errorf("archive job %s failed", curJob.ID)
		}

		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return &curJob, ctx.Err()
		case <-timer.C:
		}

		polled, found, pollErr := pollArchiveJobStatus(ctx, client, apiBase, curJob.ID)
		if pollErr != nil {
			if ctx.Err() != nil {
				return &curJob, ctx.Err()
			}
			// Transient error: back off cleanly and retry.
			if !opts.AsJSON {
				fmt.Fprintf(out, "  [poll warning] %v (retrying in %s)\n", pollErr, backoff)
			}
		} else if found {
			consecutiveMisses = 0
			curJob = polled
			if curJob.Status != lastStatus {
				lastStatus = curJob.Status
				if !opts.AsJSON {
					workerNote := ""
					if curJob.ClaimedBy != "" {
						workerNote = " worker=" + curJob.ClaimedBy
					}
					fmt.Fprintf(out, "  [job %s] status=%s%s\n", curJob.ID, curJob.Status, workerNote)
				}
			}
		} else {
			// Job may have aged off the top-50 /api/v1/archive/jobs queue after completing;
			// check GET /api/v1/repos/<type>/<repo> before counting as a miss.
			wantRev := strings.TrimSpace(opts.Revision)
			if wantRev == "" {
				wantRev = strings.TrimSpace(curJob.Revision)
			}
			if indexed, rev := checkRepoIndexedInCatalog(ctx, client, apiBase, effType, repoID, wantRev); indexed {
				curJob.Status = "completed"
				if rev != "" && curJob.Revision == "" {
					curJob.Revision = rev
				}
				continue
			}
			consecutiveMisses++
			if consecutiveMisses >= maxConsecutiveMisses {
				return &curJob, fmt.Errorf("archive job %s for %s/%s not found in queue after %d consecutive polls and repo is not present in catalog",
					curJob.ID, effType, repoID, consecutiveMisses)
			}
		}

		backoff = backoff * 3 / 2
		if backoff > maxBackoff {
			backoff = maxBackoff
		}
	}
}

func checkRepoIndexedInCatalog(ctx context.Context, client *http.Client, apiBase, repoType, repoID, wantRev string) (bool, string) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("%s/api/v1/repos/%s/%s", apiBase, repoType, repoID), nil)
	if err != nil {
		return false, ""
	}
	resp, err := client.Do(req)
	if err != nil {
		return false, ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return false, ""
	}
	var entry catalog.Entry
	if err := json.NewDecoder(io.LimitReader(resp.Body, 32<<20)).Decode(&entry); err != nil {
		return false, ""
	}
	if strings.EqualFold(entry.Manifest.RepoID, repoID) && strings.TrimSpace(entry.Manifest.InfoHashV2) != "" {
		w := strings.TrimSpace(wantRev)
		if w != "" && !strings.EqualFold(w, "main") && !strings.EqualFold(w, "master") {
			if !strings.EqualFold(strings.TrimSpace(entry.Manifest.Revision), w) {
				return false, ""
			}
		}
		return true, entry.Manifest.Revision
	}
	return false, ""
}

func pollArchiveJobStatus(ctx context.Context, client *http.Client, apiBase, jobID string) (catalog.ArchiveJob, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiBase+"/api/v1/archive/jobs", nil)
	if err != nil {
		return catalog.ArchiveJob{}, false, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return catalog.ArchiveJob{}, false, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return catalog.ArchiveJob{}, false, err
	}
	if resp.StatusCode != http.StatusOK {
		return catalog.ArchiveJob{}, false, fmt.Errorf("GET /api/v1/archive/jobs returned HTTP %d", resp.StatusCode)
	}
	var list struct {
		Items []catalog.ArchiveJob `json:"items"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		return catalog.ArchiveJob{}, false, err
	}
	for _, it := range list.Items {
		if it.ID == jobID {
			return it, true, nil
		}
	}
	return catalog.ArchiveJob{}, false, nil
}
