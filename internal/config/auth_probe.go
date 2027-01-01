package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// NativeAuthStatus는 CSP 네이티브 자격 증명 체인의 로컬 준비 상태 요약이다.
// 비밀 파일 원문이나 환경 변수 값은 절대 읽거나 포함하지 않는다.
type NativeAuthStatus struct {
	Ready     bool   `json:"ready"`
	Source    string `json:"source,omitempty"`
	LoginHint string `json:"loginHint,omitempty"`
}

// ProbeNativeAuth는 표준 환경 변수와 설정 파일 존재 여부(os.Stat)만으로 CSP 네이티브 인증 준비 상태를 점검한다.
func ProbeNativeAuth(profileName string, prof ProfileConfig) NativeAuthStatus {
	driver := strings.ToLower(strings.TrimSpace(prof.Driver))
	home, _ := os.UserHomeDir()

	switch driver {
	case "s3":
		hint := "aws sso login"
		if p := strings.TrimSpace(prof.AWSProfile); p != "" {
			hint = fmt.Sprintf("aws sso login --profile %s", p)
		}
		if hasEnv("AWS_WEB_IDENTITY_TOKEN_FILE") {
			return NativeAuthStatus{Ready: true, Source: "env:AWS_WEB_IDENTITY_TOKEN_FILE", LoginHint: hint}
		}
		if hasEnv("AWS_CONTAINER_CREDENTIALS_RELATIVE_URI") {
			return NativeAuthStatus{Ready: true, Source: "env:AWS_CONTAINER_CREDENTIALS_RELATIVE_URI", LoginHint: hint}
		}
		if hasEnv("AWS_ACCESS_KEY_ID") && hasEnv("AWS_SECRET_ACCESS_KEY") {
			return NativeAuthStatus{Ready: true, Source: "env:AWS_ACCESS_KEY_ID", LoginHint: hint}
		}
		if credPath := strings.TrimSpace(os.Getenv("AWS_SHARED_CREDENTIALS_FILE")); credPath != "" && fileExists(credPath) {
			return NativeAuthStatus{Ready: true, Source: "file:AWS_SHARED_CREDENTIALS_FILE", LoginHint: hint}
		}
		if cfgPath := strings.TrimSpace(os.Getenv("AWS_CONFIG_FILE")); cfgPath != "" && fileExists(cfgPath) {
			return NativeAuthStatus{Ready: true, Source: "file:AWS_CONFIG_FILE", LoginHint: hint}
		}
		if home != "" {
			if fileExists(filepath.Join(home, ".aws", "credentials")) {
				return NativeAuthStatus{Ready: true, Source: "file:~/.aws/credentials", LoginHint: hint}
			}
			if fileExists(filepath.Join(home, ".aws", "config")) {
				return NativeAuthStatus{Ready: true, Source: "file:~/.aws/config", LoginHint: hint}
			}
		}
		if hasEnv("AWS_PROFILE") {
			return NativeAuthStatus{Ready: false, Source: "env:AWS_PROFILE", LoginHint: hint}
		}
		return NativeAuthStatus{Ready: false, LoginHint: hint}

	case "azblob":
		hint := "az login"
		if hasEnv("AZURE_CLIENT_ID") && hasEnv("AZURE_TENANT_ID") {
			return NativeAuthStatus{Ready: true, Source: "env:AZURE_CLIENT_ID", LoginHint: hint}
		}
		if hasEnv("AZURE_FEDERATED_TOKEN_FILE") {
			return NativeAuthStatus{Ready: true, Source: "env:AZURE_FEDERATED_TOKEN_FILE", LoginHint: hint}
		}
		if hasEnv("IDENTITY_ENDPOINT") {
			return NativeAuthStatus{Ready: true, Source: "env:IDENTITY_ENDPOINT", LoginHint: hint}
		}
		if azDir := strings.TrimSpace(os.Getenv("AZURE_CONFIG_DIR")); azDir != "" {
			if fileExists(filepath.Join(azDir, "azureProfile.json")) {
				return NativeAuthStatus{Ready: true, Source: "file:AZURE_CONFIG_DIR/azureProfile.json", LoginHint: hint}
			}
		}
		if home != "" && fileExists(filepath.Join(home, ".azure", "azureProfile.json")) {
			return NativeAuthStatus{Ready: true, Source: "file:~/.azure/azureProfile.json", LoginHint: hint}
		}
		return NativeAuthStatus{Ready: false, LoginHint: hint}

	case "gcs":
		hint := "gcloud auth application-default login"
		if cf := strings.TrimSpace(prof.CredentialsFile); cf != "" && fileExists(cf) {
			return NativeAuthStatus{Ready: true, Source: "file:credentials_file", LoginHint: hint}
		}
		if gac := strings.TrimSpace(os.Getenv("GOOGLE_APPLICATION_CREDENTIALS")); gac != "" && fileExists(gac) {
			return NativeAuthStatus{Ready: true, Source: "file:GOOGLE_APPLICATION_CREDENTIALS", LoginHint: hint}
		}
		if hasEnv("GCE_METADATA_HOST") {
			return NativeAuthStatus{Ready: true, Source: "env:GCE_METADATA_HOST", LoginHint: hint}
		}
		if cfgDir := strings.TrimSpace(os.Getenv("CLOUDSDK_CONFIG")); cfgDir != "" {
			if fileExists(filepath.Join(cfgDir, "application_default_credentials.json")) {
				return NativeAuthStatus{Ready: true, Source: "file:CLOUDSDK_CONFIG/application_default_credentials.json", LoginHint: hint}
			}
		}
		if home != "" && fileExists(filepath.Join(home, ".config", "gcloud", "application_default_credentials.json")) {
			return NativeAuthStatus{Ready: true, Source: "file:~/.config/gcloud/application_default_credentials.json", LoginHint: hint}
		}
		return NativeAuthStatus{Ready: false, LoginHint: hint}

	case "oci":
		hint := "oci session authenticate"
		if cf := strings.TrimSpace(prof.CredentialsFile); cf != "" && fileExists(cf) {
			return NativeAuthStatus{Ready: true, Source: "file:credentials_file", LoginHint: hint}
		}
		if hasEnv("OCI_RESOURCE_PRINCIPAL_VERSION") {
			return NativeAuthStatus{Ready: true, Source: "env:OCI_RESOURCE_PRINCIPAL_VERSION", LoginHint: hint}
		}
		if hasEnv("OCI_CLI_AUTH") {
			return NativeAuthStatus{Ready: true, Source: "env:OCI_CLI_AUTH", LoginHint: hint}
		}
		if cfgPath := strings.TrimSpace(os.Getenv("OCI_CONFIG_FILE")); cfgPath != "" && fileExists(cfgPath) {
			return NativeAuthStatus{Ready: true, Source: "file:OCI_CONFIG_FILE", LoginHint: hint}
		}
		if home != "" && fileExists(filepath.Join(home, ".oci", "config")) {
			return NativeAuthStatus{Ready: true, Source: "file:~/.oci/config", LoginHint: hint}
		}
		return NativeAuthStatus{Ready: false, LoginHint: hint}

	case "ibmcos":
		hint := "ibmcloud login"
		for _, env := range []string{"IBMCLOUD_API_KEY", "IC_API_KEY", "IBM_API_KEY", "IBM_COS_API_KEY"} {
			if hasEnv(env) {
				return NativeAuthStatus{Ready: true, Source: "env:" + env, LoginHint: hint}
			}
		}
		if home != "" && fileExists(filepath.Join(home, ".bluemix", "config.json")) {
			return NativeAuthStatus{Ready: true, Source: "file:~/.bluemix/config.json", LoginHint: hint}
		}
		return NativeAuthStatus{Ready: false, LoginHint: hint}

	default:
		hint := fmt.Sprintf("printf '%%s' '<SECRET>' | oss auth set-secret %s", profileName)
		return NativeAuthStatus{Ready: false, LoginHint: hint}
	}
}

func hasEnv(key string) bool {
	v, ok := os.LookupEnv(key)
	return ok && strings.TrimSpace(v) != ""
}

func fileExists(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && !fi.IsDir()
}
