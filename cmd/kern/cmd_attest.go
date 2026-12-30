package main

// kern attest - create or verify KERN-signed in-toto/SLSA provenance bundles.
//
// create runs inside a KERN job: it reads ACTIONS_ID_TOKEN_REQUEST_URL and
// ACTIONS_ID_TOKEN_REQUEST_TOKEN and asks the control plane to sign an in-toto
// Statement v1 over the supplied file digests. verify checks a DSSE bundle
// against the KERN issuer JWKS without needing a KERN account.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/dvorinka/kern/internal/oidc"
)

func (c *cli) cmdAttest(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: kern attest create|verify ...")
	}
	switch args[0] {
	case "create":
		return c.cmdAttestCreate(ctx, args[1:])
	case "verify":
		return c.cmdAttestVerify(ctx, args[1:])
	default:
		return fmt.Errorf("unknown attest subcommand %q (expected create or verify)", args[0])
	}
}

type attestSubject struct {
	Name   string            `json:"name"`
	Digest map[string]string `json:"digest"`
}

func (c *cli) cmdAttestCreate(ctx context.Context, args []string) error {
	opts, paths := parseFlags(args, "output", "subject-checksums", "subject-path")
	if op := opts["subject-path"]; op != "" {
		paths = append(paths, op)
	}
	checksums := opts["subject-checksums"]
	if len(paths) == 0 && checksums == "" {
		return fmt.Errorf("usage: kern attest create [--output FILE] (--subject-path GLOB | <path>...) | --subject-checksums FILE")
	}
	reqURL := strings.TrimSpace(os.Getenv("ACTIONS_ID_TOKEN_REQUEST_URL"))
	reqToken := strings.TrimSpace(os.Getenv("ACTIONS_ID_TOKEN_REQUEST_TOKEN"))
	if reqURL == "" || reqToken == "" {
		return errors.New("KERN job OIDC is unavailable: ACTIONS_ID_TOKEN_REQUEST_URL/ACTIONS_ID_TOKEN_REQUEST_TOKEN are not set. " +
			"The job must declare `permissions: {id-token: write}`, run at trusted/protected/deployment trust, " +
			"and KERN_OIDC_ISSUER_KEY_FILE must be configured on the KERN API")
	}
	endpoint, err := attestationEndpoint(reqURL)
	if err != nil {
		return err
	}
	var subjects []attestSubject
	if checksums != "" {
		list, err := subjectsFromChecksums(checksums)
		if err != nil {
			return err
		}
		subjects = append(subjects, list...)
	}
	if len(paths) > 0 {
		list, err := subjectsFromPaths(paths)
		if err != nil {
			return err
		}
		subjects = append(subjects, list...)
	}
	if len(subjects) == 0 {
		return errors.New("no subjects matched the supplied paths")
	}
	body, err := json.Marshal(map[string]any{"subjects": subjects})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(string(body)))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+reqToken)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	hc := &http.Client{Timeout: 60 * time.Second}
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("request provenance signature: %w", err)
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("provenance signing failed (%s): %s", resp.Status, strings.TrimSpace(string(respBody)))
	}
	var out struct {
		Bundle   json.RawMessage `json:"bundle"`
		Issuer   string          `json:"issuer"`
		KeyID    string          `json:"key_id"`
		JWKSURI  string          `json:"jwks_uri"`
		Subjects int             `json:"subjects"`
	}
	if err := json.Unmarshal(respBody, &out); err != nil {
		return fmt.Errorf("decode provenance response: %w", err)
	}
	if len(out.Bundle) == 0 {
		return errors.New("provenance response is missing the bundle")
	}
	output := opts["output"]
	if output == "" {
		output = "provenance.intoto.dsse.json"
	}
	var pretty map[string]any
	if err := json.Unmarshal(out.Bundle, &pretty); err != nil {
		return fmt.Errorf("decode DSSE bundle: %w", err)
	}
	data, err := json.MarshalIndent(pretty, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if err := os.WriteFile(output, data, 0o644); err != nil {
		return err
	}
	c.orJSON(map[string]any{
		"output": output, "subjects": out.Subjects, "issuer": out.Issuer,
		"key_id": out.KeyID, "jwks_uri": out.JWKSURI,
	}, func() {
		fmt.Printf("provenance signed: %d subject(s) -> %s\n", out.Subjects, output)
		fmt.Printf("issuer: %s\nkey: %s\nverify with: kern attest verify %s --issuer %s\n",
			out.Issuer, out.KeyID, output, out.Issuer)
	})
	return nil
}

func (c *cli) cmdAttestVerify(ctx context.Context, args []string) error {
	opts, pos := parseFlags(args, "issuer", "jwks-url", "output")
	if len(pos) != 1 {
		return fmt.Errorf("usage: kern attest verify <bundle> [--issuer URL | --jwks-url URL]")
	}
	raw, err := os.ReadFile(pos[0])
	if err != nil {
		return err
	}
	var env oidc.DSSEEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return fmt.Errorf("decode DSSE bundle: %w", err)
	}
	jwksURL := strings.TrimSpace(opts["jwks-url"])
	if jwksURL == "" {
		issuer := strings.TrimRight(strings.TrimSpace(opts["issuer"]), "/")
		if issuer == "" {
			return errors.New("verify needs --issuer URL or --jwks-url URL")
		}
		jwksURL = issuer + "/.well-known/jwks.json"
	}
	hc := &http.Client{Timeout: 15 * time.Second}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, jwksURL, nil)
	if err != nil {
		return err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("fetch JWKS: %w", err)
	}
	defer resp.Body.Close()
	jwks, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("fetch JWKS failed (%s): %s", resp.Status, strings.TrimSpace(string(jwks)))
	}
	payload, err := oidc.VerifyDSSE(jwks, env)
	if err != nil {
		return fmt.Errorf("verify provenance: %w", err)
	}
	var doc struct {
		Type          string `json:"_type"`
		PredicateType string `json:"predicateType"`
		Subject       []struct {
			Name   string            `json:"name"`
			Digest map[string]string `json:"digest"`
		} `json:"subject"`
	}
	if err := json.Unmarshal(payload, &doc); err != nil {
		return fmt.Errorf("decode statement: %w", err)
	}
	if opts["output"] != "" {
		if err := os.WriteFile(opts["output"], payload, 0o644); err != nil {
			return err
		}
	}
	c.orJSON(map[string]any{
		"verified": true, "statement_type": doc.Type,
		"predicate_type": doc.PredicateType, "subjects": doc.Subject,
		"key_id": env.Signatures[0].KeyID,
	}, func() {
		fmt.Printf("verified: %s (%s)\n", doc.Type, doc.PredicateType)
		fmt.Printf("key: %s\n", env.Signatures[0].KeyID)
		for _, s := range doc.Subject {
			fmt.Printf("subject: %s sha256:%s\n", s.Name, s.Digest["sha256"])
		}
	})
	return nil
}

func attestationEndpoint(requestURL string) (string, error) {
	u, err := url.Parse(requestURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", fmt.Errorf("invalid ACTIONS_ID_TOKEN_REQUEST_URL %q", requestURL)
	}
	const suffix = "/oidc-token"
	if !strings.HasSuffix(u.Path, suffix) {
		return "", fmt.Errorf("unexpected ACTIONS_ID_TOKEN_REQUEST_URL path %q (expected .../oidc-token)", u.Path)
	}
	u.Path = strings.TrimSuffix(u.Path, suffix) + "/attestations"
	u.RawQuery = ""
	return u.String(), nil
}

func subjectsFromChecksums(file string) ([]attestSubject, error) {
	raw, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	base := filepath.Dir(file)
	var out []attestSubject
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			return nil, fmt.Errorf("malformed checksum line %q", line)
		}
		sum := strings.ToLower(fields[0])
		name := strings.TrimPrefix(fields[1], "*")
		if _, err := hex.DecodeString(sum); err != nil || len(sum) != 64 {
			return nil, fmt.Errorf("invalid sha256 %q in %s", fields[0], file)
		}
		if _, err := os.Stat(filepath.Join(base, name)); err != nil {
			return nil, fmt.Errorf("checksum subject %s: %w", name, err)
		}
		out = append(out, attestSubject{Name: filepath.ToSlash(name), Digest: map[string]string{"sha256": sum}})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no subjects found in %s", file)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func subjectsFromPaths(patterns []string) ([]attestSubject, error) {
	cwd, _ := os.Getwd()
	var files []string
	for _, pattern := range patterns {
		matches, err := filepath.Glob(pattern)
		if err != nil {
			return nil, fmt.Errorf("invalid glob %q: %w", pattern, err)
		}
		if len(matches) == 0 {
			if _, err := os.Stat(pattern); err == nil {
				matches = []string{pattern}
			} else {
				return nil, fmt.Errorf("no files match %q", pattern)
			}
		}
		for _, m := range matches {
			info, err := os.Stat(m)
			if err != nil {
				return nil, err
			}
			if info.IsDir() {
				err := filepath.WalkDir(m, func(path string, d os.DirEntry, err error) error {
					if err != nil {
						return err
					}
					if !d.IsDir() {
						files = append(files, path)
					}
					return nil
				})
				if err != nil {
					return nil, err
				}
				continue
			}
			files = append(files, m)
		}
	}
	if len(files) == 0 {
		return nil, errors.New("no subject files matched")
	}
	sort.Strings(files)
	var out []attestSubject
	seen := map[string]bool{}
	for _, f := range files {
		name := filepath.ToSlash(f)
		if cwd != "" {
			if rel, err := filepath.Rel(cwd, f); err == nil && !strings.HasPrefix(rel, "..") {
				name = filepath.ToSlash(rel)
			}
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		fh, err := os.Open(f)
		if err != nil {
			return nil, err
		}
		h := sha256.New()
		_, copyErr := io.Copy(h, fh)
		_ = fh.Close()
		if copyErr != nil {
			return nil, copyErr
		}
		out = append(out, attestSubject{Name: name, Digest: map[string]string{"sha256": hex.EncodeToString(h.Sum(nil))}})
	}
	return out, nil
}
