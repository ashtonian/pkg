package credname

import (
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIsSensitiveName(t *testing.T) {
	tests := []struct {
		name string
		want bool
	}{
		{"Password", true},
		{"Passwords", true},
		{"DBPassword", true},
		{"dbpassword", true},
		{"db_password", true},
		{"Passwd", true},
		{"SMTPPwd", true},
		{"RedisPass", true},
		{"Passphrase", true},
		{"ClientSecret", true},
		{"AccessToken", true},
		{"accesstoken", true},
		{"Tokens", true},
		{"KeyPath", true},
		{"JWTKey", true},
		{"AWSAccessKeyID", true},
		{"MailAPIKey", true},
		{"APIKEY", true},
		{"APIkey", true},
		{"MyAPIkey", true},
		{"upstream_APIkeys", true},
		{"DBpassword", true},
		{"APItoken", true},
		{"x-api-key", true},
		{"SigningKeys", true},
		{"Credential", true},
		{"Creds", true},
		{"SMSAuth", true},
		{"OAuth2Token", true},
		{"GatewayAuthorization", true},
		{"ErrorDSN", true},
		{"PrivateKey", true},
		{"secretkey", true},
		{"awsaccesskey", true},
		{"privatekeys", true},
		{"JWT", true},
		{"UserJWTs", true},
		{"UpstreamBearer", true},
		{"webhook_url", true},
		{"slackwebhook", true},
		{"WebhookSignature", true},
		{"HMAC", true},
		{"blob_sas", true},
		{"PasswordSalt", true},
		{"otp", true},
		{"TOTPSeed", true},
		{"passcode", true},
		{"CardPIN", true},
		{"PINs", true},
		{"license", true},
		{"ProductLicenses", true},
		{"client_assertion", true},

		{"Keyspace", false},
		{"Tokenizer", false},
		{"Monkey", false},
		{"Hotkey", false},
		{"Bypass", false},
		{"AuthenticationMode", false},
		{"Host", false},
		{"Port", false},
		{"Address", false},
		{"Jwtish", false},
		{"Forbearance", false},
		{"Hook", false},
		{"Signatureless", false},
		{"HMACSHA", false},
		{"Sasquatch", false},
		{"Salted", false},
		{"Otpauth", false},
		{"Totpath", false},
		{"Passcodeless", false},
		{"Spinning", false},
		{"Mapping", false},
		{"Licensee", false},
		{"Assertive", false},
		{"SessionStore", false},
		{"SID", false},
		{"cookie_name", false},
		{"SeedData", false},
		{"NonceSize", false},
		{"TicketQueue", false},
		{"StatusCode", false},
		{"Code", false},
		{"cert_file", false},
		{"", false},
		{"__", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, IsSensitiveName(tt.name))
		})
	}
}

// A URL's query parameter is judged by the field-name words and by those an
// HTTP message adds, whole: sig is not the sig of design or assign.
func TestIsSensitiveQueryParam(t *testing.T) {
	tests := []struct {
		name string
		want bool
	}{
		{"sig", true},
		{"Sig", true},
		{"sigs", true},
		{"upload_sig", true},
		{"session", true},
		{"sessionid", true},
		{"jsessionid", true},
		{"sid", true},
		{"cookie", true},
		{"cookies", true},
		{"X-Amz-Signature", true},
		{"access_token", true},
		{"api_key", true},
		{"pin", true},
		{"code", true},
		{"Code", true},
		{"CODE", true},

		{"design", false},
		{"assign", false},
		{"signal", false},
		{"side", false},
		{"page", false},
		{"sv", false},
		{"se", false},
		{"sp", false},
		{"state", false},
		{"country_code", false},
		{"postal_code", false},
		{"status_code", false},
		{"codes", false},
		{"", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, IsSensitiveQueryParam(tt.name))
		})
	}
}

func TestCaseWords(t *testing.T) {
	tests := []struct {
		run  string
		want []string
	}{
		{"HTTPAuthMode", []string{"HTTP", "Auth", "Mode"}},
		{"APIKey", []string{"API", "Key"}},
		{"APIKEY", []string{"APIKEY"}},
		{"AWSAccessKeyID", []string{"AWS", "Access", "Key", "ID"}},
		{"S3Secret", []string{"S", "3", "Secret"}},
		{"OAuth2Token", []string{"O", "Auth", "2", "Token"}},
		{"UserJWTs", []string{"User", "JWTs"}},
		{"PINsByUser", []string{"PINs", "By", "User"}},
		{"DBSslMode", []string{"DB", "Ssl", "Mode"}},
		{"IsHTTPSsl", []string{"Is", "HTTP", "Ssl"}},
		{"Keyspace", []string{"Keyspace"}},
		{"ÜberKey", []string{"Über", "Key"}},
	}
	for _, tt := range tests {
		t.Run(tt.run, func(t *testing.T) {
			assert.Equal(t, tt.want, slices.Collect(caseWords(tt.run)))
		})
	}
}

// Judging a name allocates nothing: map keys are judged on every diff and
// redacted print.
func TestIsSensitiveName_DoesNotAllocate(t *testing.T) {
	for _, name := range []string{"AWSAccessKeyID", "Keyspace", "db_password", "ÜberKey", "MyAPIkey", "UserJWTs", "webhook_url", "TOTP", "Spinning"} {
		assert.Zero(t, testing.AllocsPerRun(100, func() { IsSensitiveName(name) }), name)
	}
	for _, name := range []string{"sig", "X-Amz-Signature", "design", "jsessionid", "code", "country_code"} {
		assert.Zero(t, testing.AllocsPerRun(100, func() { IsSensitiveQueryParam(name) }), name)
	}
}

// Both credential sets are fixed-size arrays: a slice could be appended to or
// resliced at run time, changing what is redacted for every caller.
func TestCredentialSetsAreArrays(t *testing.T) {
	assert.Equal(t, reflect.Array, reflect.TypeOf(credentialWords).Kind())
	assert.Equal(t, reflect.Array, reflect.TypeOf(queryParamWords).Kind())
	assert.Equal(t, reflect.Array, reflect.TypeOf(queryParamNames).Kind())
}

// docs/schema.md lists each table in prose, in the table's order.
func TestCredentialWords_MatchTheDocs(t *testing.T) {
	doc, err := os.ReadFile("../../docs/schema.md")
	require.NoError(t, err)
	tests := []struct {
		intro, end string
		want       []string
	}{
		{"one of its words is a credential word — ", " — ", credentialWords[:]},
		{"that name a credential in an HTTP message — ", " — ", queryParamWords[:]},
		{"whose whole name, in any letter case, is ", ":", queryParamNames[:]},
	}
	for _, tt := range tests {
		t.Run(tt.intro, func(t *testing.T) {
			_, rest, found := strings.Cut(string(doc), tt.intro)
			require.True(t, found, "docs/schema.md no longer introduces the list")
			list, _, found := strings.Cut(rest, tt.end)
			require.True(t, found, "docs/schema.md no longer ends the list with %q", tt.end)
			var documented []string
			for _, quoted := range regexp.MustCompile("`[a-z]+`").FindAllString(list, -1) {
				documented = append(documented, strings.Trim(quoted, "`"))
			}
			assert.Equal(t, tt.want, documented)
		})
	}
}
