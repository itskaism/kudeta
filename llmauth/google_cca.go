// SPDX-License-Identifier: AGPL-3.0-or-later
package llmauth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"runtime"
	"strings"
	"time"
)

const (
	antigravityDailyEndpoint   = "https://daily-cloudcode-pa.googleapis.com"
	antigravitySandboxEndpoint = "https://daily-cloudcode-pa.sandbox.googleapis.com"
	geminiCLIEndpoint          = "https://cloudcode-pa.googleapis.com"

	defaultAntigravityVersion = "2.8.0"
	defaultGeminiCLIVersion   = "0.46.0"

	ccaOnboardTimeout      = 30 * time.Second
	ccaAntigravityPollWait = 1 * time.Second
	ccaGeminiCLIPollWait   = 3 * time.Second
	ccaGeminiCLIMaxPolls   = 10
)

// AntigravityUserAgent builds the Cloud Code Assist User-Agent expected by
// daily-cloudcode-pa.googleapis.com (overridable via KUDETA_ANTIGRAVITY_*).
func AntigravityUserAgent() string {
	version := strings.TrimSpace(os.Getenv("KUDETA_ANTIGRAVITY_VERSION"))
	if version == "" {
		version = strings.TrimSpace(os.Getenv("PI_AI_ANTIGRAVITY_VERSION"))
	}
	if version == "" {
		version = defaultAntigravityVersion
	}
	cl := strings.TrimSpace(os.Getenv("KUDETA_ANTIGRAVITY_CL"))
	if cl == "" {
		cl = "963137146"
	}
	osType := strings.TrimSpace(os.Getenv("KUDETA_ANTIGRAVITY_OS"))
	if osType == "" {
		osType = "darwin"
	}
	arch := strings.TrimSpace(os.Getenv("KUDETA_ANTIGRAVITY_ARCH"))
	if arch == "" {
		arch = "arm64"
	}
	return fmt.Sprintf("antigravity/hub/%s (aidev_client; os_type=%s; arch=%s; cl=%s)", version, osType, arch, cl)
}

// GeminiCLIHeaders returns the User-Agent and Client-Metadata headers expected
// by cloudcode-pa.googleapis.com for Gemini CLI requests.
func GeminiCLIHeaders(modelID string) map[string]string {
	version := strings.TrimSpace(os.Getenv("KUDETA_GEMINI_CLI_VERSION"))
	if version == "" {
		version = strings.TrimSpace(os.Getenv("PI_AI_GEMINI_CLI_VERSION"))
	}
	if version == "" {
		version = defaultGeminiCLIVersion
	}
	if strings.TrimSpace(modelID) == "" {
		modelID = "gemini-3.1-pro-preview"
	}
	plat := runtime.GOOS
	if plat == "windows" {
		plat = "win32"
	}
	arch := runtime.GOARCH
	if arch == "amd64" {
		arch = "x64"
	}
	return map[string]string{
		"User-Agent":      fmt.Sprintf("GeminiCLI/%s/%s (%s; %s; terminal)", version, modelID, plat, arch),
		"Client-Metadata": "ideType=IDE_UNSPECIFIED,platform=PLATFORM_UNSPECIFIED,pluginType=GEMINI",
	}
}

var googleValidationURLRe = regexp.MustCompile(`https://accounts\.google\.com/[^\s"'<>]+`)

func formatGoogleValidationErr(rawBody, email string) string {
	u := googleValidationURLRe.FindString(rawBody)
	if u == "" {
		return ""
	}
	who := ""
	if strings.TrimSpace(email) != "" {
		who = fmt.Sprintf(" for %s", email)
	}
	return fmt.Sprintf("Google account verification is required%s. Open %s, complete verification, then retry.", who, u)
}

type ccaLoadCodeAssistResp struct {
	CurrentTier             *struct{ ID string `json:"id"` } `json:"currentTier"`
	PaidTier                *struct{ ID string `json:"id"` } `json:"paidTier"`
	AllowedTiers            []struct {
		ID        string `json:"id"`
		IsDefault bool   `json:"isDefault"`
	} `json:"allowedTiers"`
	IneligibleTiers []struct {
		TierID        string `json:"tierId"`
		ReasonMessage string `json:"reasonMessage"`
		ValidationURL string `json:"validationUrl"`
	} `json:"ineligibleTiers"`
	CloudAICompanionProject string `json:"cloudaicompanionProject"`
}

type ccaOnboardOperation struct {
	Name  string `json:"name"`
	Done  bool   `json:"done"`
	Error *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
	Response *struct {
		RawProject json.RawMessage `json:"cloudaicompanionProject"`
	} `json:"response"`
}

func (o *ccaOnboardOperation) projectID() string {
	if o == nil || o.Response == nil || len(o.Response.RawProject) == 0 {
		return ""
	}
	var asString string
	if json.Unmarshal(o.Response.RawProject, &asString) == nil && strings.TrimSpace(asString) != "" {
		return strings.TrimSpace(asString)
	}
	var asObj struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(o.Response.RawProject, &asObj) == nil && strings.TrimSpace(asObj.ID) != "" {
		return strings.TrimSpace(asObj.ID)
	}
	return ""
}

func ccaDoJSON(ctx context.Context, client *http.Client, method, endpoint string, headers map[string]string, body any) (int, []byte, error) {
	var bodyReader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		bodyReader = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, bodyReader)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxOAuthResponseBytes))
	return resp.StatusCode, raw, err
}

func antigravityControlBase(creds *Credentials) string {
	if v := strings.TrimSpace(os.Getenv("KUDETA_ANTIGRAVITY_ENDPOINT")); v != "" {
		return strings.TrimRight(v, "/")
	}
	if creds != nil && strings.TrimSpace(creds.APIEndpoint) != "" {
		return strings.TrimRight(creds.APIEndpoint, "/")
	}
	return antigravityDailyEndpoint
}

func geminiCLIControlBase(creds *Credentials) string {
	if v := strings.TrimSpace(os.Getenv("KUDETA_GEMINI_CLI_ENDPOINT")); v != "" {
		return strings.TrimRight(v, "/")
	}
	if creds != nil && strings.TrimSpace(creds.APIEndpoint) != "" {
		return strings.TrimRight(creds.APIEndpoint, "/")
	}
	return geminiCLIEndpoint
}

// provisionGoogleAntigravityProject discovers or onboards the user's Cloud Code
// Assist project on daily-cloudcode-pa.googleapis.com and records project_id.
func provisionGoogleAntigravityProject(ctx context.Context, client *http.Client, creds *Credentials) error {
	base := antigravityControlBase(creds)
	headers := map[string]string{
		"Authorization": "Bearer " + creds.AccessToken,
		"User-Agent":    AntigravityUserAgent(),
	}
	meta := map[string]any{"ideType": "ANTIGRAVITY"}

	load := func(projectID string) (*ccaLoadCodeAssistResp, error) {
		reqBody := map[string]any{"metadata": meta}
		if projectID != "" {
			reqBody["cloudaicompanionProject"] = projectID
		}
		status, raw, err := ccaDoJSON(ctx, client, http.MethodPost, base+"/v1internal:loadCodeAssist", headers, reqBody)
		if err != nil {
			return nil, fmt.Errorf("Antigravity loadCodeAssist failed: %w", err)
		}
		if status != http.StatusOK {
			if vmsg := formatGoogleValidationErr(string(raw), creds.Email); vmsg != "" {
				return nil, errors.New(vmsg)
			}
			return nil, fmt.Errorf("Antigravity loadCodeAssist failed (HTTP %d): %s", status, clipErrText(string(raw)))
		}
		var out ccaLoadCodeAssistResp
		if err := json.Unmarshal(raw, &out); err != nil {
			return nil, fmt.Errorf("Antigravity loadCodeAssist invalid JSON: %w", err)
		}
		return &out, nil
	}

	initial, err := load("")
	if err != nil {
		return err
	}
	if initial.PaidTier == nil && strings.TrimSpace(initial.CloudAICompanionProject) != "" {
		if refreshed, rerr := load(strings.TrimSpace(initial.CloudAICompanionProject)); rerr == nil {
			initial = refreshed
		}
	}

	freeAllowed := false
	for _, tier := range initial.AllowedTiers {
		if tier.ID == "free-tier" {
			freeAllowed = true
			break
		}
	}
	if !freeAllowed {
		for _, inel := range initial.IneligibleTiers {
			if inel.TierID == "free-tier" && strings.TrimSpace(inel.ReasonMessage) != "" {
				if strings.TrimSpace(inel.ValidationURL) != "" {
					return fmt.Errorf("%s (%s)", strings.TrimSpace(inel.ReasonMessage), strings.TrimSpace(inel.ValidationURL))
				}
				return errors.New(strings.TrimSpace(inel.ReasonMessage))
			}
		}
	}

	if initial.CurrentTier == nil {
		onboardCtx, cancel := context.WithTimeout(ctx, ccaOnboardTimeout)
		defer cancel()
		status, raw, err := ccaDoJSON(onboardCtx, client, http.MethodPost, base+"/v1internal:onboardUser", headers, map[string]any{
			"tierId":   "free-tier",
			"metadata": meta,
		})
		if err != nil {
			return fmt.Errorf("Antigravity onboardUser failed: %w", err)
		}
		if status != http.StatusOK {
			if vmsg := formatGoogleValidationErr(string(raw), creds.Email); vmsg != "" {
				return errors.New(vmsg)
			}
			return fmt.Errorf("Antigravity onboardUser failed (HTTP %d): %s", status, clipErrText(string(raw)))
		}
		var op ccaOnboardOperation
		if err := json.Unmarshal(raw, &op); err != nil {
			return fmt.Errorf("Antigravity onboardUser invalid JSON: %w", err)
		}
		for !op.Done {
			if strings.TrimSpace(op.Name) == "" {
				return errors.New("Antigravity onboardUser returned an incomplete operation without a name")
			}
			select {
			case <-onboardCtx.Done():
				return errors.New("Antigravity project onboarding timed out")
			case <-time.After(ccaAntigravityPollWait):
			}
			pStatus, pRaw, pErr := ccaDoJSON(onboardCtx, client, http.MethodGet, base+"/v1internal/"+op.Name, headers, nil)
			if pErr != nil {
				return fmt.Errorf("Antigravity onboardUser poll failed: %w", pErr)
			}
			if pStatus != http.StatusOK {
				return fmt.Errorf("Antigravity onboardUser poll failed (HTTP %d): %s", pStatus, clipErrText(string(pRaw)))
			}
			op = ccaOnboardOperation{}
			if err := json.Unmarshal(pRaw, &op); err != nil {
				return fmt.Errorf("Antigravity onboardUser poll invalid JSON: %w", err)
			}
		}
		if op.Error != nil {
			return fmt.Errorf("Antigravity onboarding error (%d): %s", op.Error.Code, clipErrText(op.Error.Message))
		}
		if pid := op.projectID(); pid != "" {
			setGoogleProjectID(creds, pid)
			return nil
		}
	}

	refreshed, err := load("")
	if err != nil {
		return err
	}
	if refreshed.PaidTier == nil && strings.TrimSpace(refreshed.CloudAICompanionProject) != "" {
		if r2, rerr := load(strings.TrimSpace(refreshed.CloudAICompanionProject)); rerr == nil {
			refreshed = r2
		}
	}
	pid := strings.TrimSpace(refreshed.CloudAICompanionProject)
	if pid == "" {
		return errors.New("Antigravity loadCodeAssist did not return a Cloud Code Assist project ID")
	}
	setGoogleProjectID(creds, pid)
	return nil
}

// provisionGoogleGeminiCLIProject discovers or onboards the user's Cloud Code
// Assist project on cloudcode-pa.googleapis.com and records project_id.
func provisionGoogleGeminiCLIProject(ctx context.Context, client *http.Client, creds *Credentials) error {
	base := geminiCLIControlBase(creds)
	envProjectID := strings.TrimSpace(os.Getenv("GOOGLE_CLOUD_PROJECT"))
	if envProjectID == "" {
		envProjectID = strings.TrimSpace(os.Getenv("GOOGLE_CLOUD_PROJECT_ID"))
	}
	headers := GeminiCLIHeaders("")
	headers["Authorization"] = "Bearer " + creds.AccessToken

	meta := map[string]any{
		"ideType":    "IDE_UNSPECIFIED",
		"platform":   "PLATFORM_UNSPECIFIED",
		"pluginType": "GEMINI",
	}
	if envProjectID != "" {
		meta["duetProject"] = envProjectID
	}
	loadReq := map[string]any{"metadata": meta}
	if envProjectID != "" {
		loadReq["cloudaicompanionProject"] = envProjectID
	}

	status, raw, err := ccaDoJSON(ctx, client, http.MethodPost, base+"/v1internal:loadCodeAssist", headers, loadReq)
	if err != nil {
		return fmt.Errorf("Gemini CLI loadCodeAssist failed: %w", err)
	}
	var data ccaLoadCodeAssistResp
	if status != http.StatusOK {
		if strings.Contains(string(raw), "SECURITY_POLICY_VIOLATED") {
			data.CurrentTier = &struct{ ID string `json:"id"` }{ID: "standard-tier"}
		} else {
			if vmsg := formatGoogleValidationErr(string(raw), creds.Email); vmsg != "" {
				return errors.New(vmsg)
			}
			return fmt.Errorf("Gemini CLI loadCodeAssist failed (HTTP %d): %s", status, clipErrText(string(raw)))
		}
	} else if err := json.Unmarshal(raw, &data); err != nil {
		return fmt.Errorf("Gemini CLI loadCodeAssist invalid JSON: %w", err)
	}

	if data.CurrentTier != nil {
		if pid := strings.TrimSpace(data.CloudAICompanionProject); pid != "" {
			setGoogleProjectID(creds, pid)
			return nil
		}
		if envProjectID != "" {
			setGoogleProjectID(creds, envProjectID)
			return nil
		}
		return errors.New("this Google Workspace account requires setting GOOGLE_CLOUD_PROJECT or GOOGLE_CLOUD_PROJECT_ID on the KUDETA server")
	}

	tierID := "free-tier"
	for _, t := range data.AllowedTiers {
		if t.IsDefault && strings.TrimSpace(t.ID) != "" {
			tierID = strings.TrimSpace(t.ID)
			break
		}
	}
	if tierID != "free-tier" && envProjectID == "" {
		return errors.New("this Google account requires setting GOOGLE_CLOUD_PROJECT or GOOGLE_CLOUD_PROJECT_ID on the KUDETA server")
	}

	onboardMeta := map[string]any{
		"ideType":    "IDE_UNSPECIFIED",
		"platform":   "PLATFORM_UNSPECIFIED",
		"pluginType": "GEMINI",
	}
	onboardReq := map[string]any{
		"tierId":   tierID,
		"metadata": onboardMeta,
	}
	if tierID != "free-tier" && envProjectID != "" {
		onboardReq["cloudaicompanionProject"] = envProjectID
		onboardMeta["duetProject"] = envProjectID
	}

	onboardStatus, onboardRaw, err := ccaDoJSON(ctx, client, http.MethodPost, base+"/v1internal:onboardUser", headers, onboardReq)
	if err != nil {
		return fmt.Errorf("Gemini CLI onboardUser failed: %w", err)
	}
	if onboardStatus != http.StatusOK {
		if vmsg := formatGoogleValidationErr(string(onboardRaw), creds.Email); vmsg != "" {
			return errors.New(vmsg)
		}
		return fmt.Errorf("Gemini CLI onboardUser failed (HTTP %d): %s", onboardStatus, clipErrText(string(onboardRaw)))
	}
	var op ccaOnboardOperation
	if err := json.Unmarshal(onboardRaw, &op); err != nil {
		return fmt.Errorf("Gemini CLI onboardUser invalid JSON: %w", err)
	}
	for attempt := 0; !op.Done && strings.TrimSpace(op.Name) != "" && attempt < ccaGeminiCLIMaxPolls; attempt++ {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(ccaGeminiCLIPollWait):
		}
		pStatus, pRaw, pErr := ccaDoJSON(ctx, client, http.MethodGet, base+"/v1internal/"+op.Name, headers, nil)
		if pErr != nil {
			return fmt.Errorf("Gemini CLI onboardUser poll failed: %w", pErr)
		}
		if pStatus != http.StatusOK {
			return fmt.Errorf("Gemini CLI onboardUser poll failed (HTTP %d): %s", pStatus, clipErrText(string(pRaw)))
		}
		op = ccaOnboardOperation{}
		if err := json.Unmarshal(pRaw, &op); err != nil {
			return fmt.Errorf("Gemini CLI onboardUser poll invalid JSON: %w", err)
		}
	}
	if op.Error != nil {
		return fmt.Errorf("Gemini CLI onboarding error (%d): %s", op.Error.Code, clipErrText(op.Error.Message))
	}
	if pid := op.projectID(); pid != "" {
		setGoogleProjectID(creds, pid)
		return nil
	}
	if envProjectID != "" {
		setGoogleProjectID(creds, envProjectID)
		return nil
	}
	return errors.New("could not discover or provision a Google Cloud Code Assist project; try setting GOOGLE_CLOUD_PROJECT on the server")
}

func setGoogleProjectID(creds *Credentials, projectID string) {
	if creds == nil || strings.TrimSpace(projectID) == "" {
		return
	}
	if creds.Extra == nil {
		creds.Extra = map[string]string{}
	}
	creds.Extra["project_id"] = strings.TrimSpace(projectID)
}
