package configtest

// CredentialExample is text holding a credential.
type CredentialExample struct {
	Name, Input string
	// Secret is what redacting Input removes, and Keep what it leaves.
	Secret, Keep string
}

// CredentialExamples is text in each shape of credential redaction recognises.
func CredentialExamples() []CredentialExample {
	examples := []CredentialExample{
		{"URL", "postgres://alice:example-password@db.test/app?sslmode=require", "example-password", "alice:"},
		{"URL context", "connect postgres://alice:example-password@db.test/app next", "example-password", "db.test/app next"},
		{"URL token", "https://example-token@api.test/path", "example-token", "api.test/path"},
		{"malformed URL", "postgres://alice:example/password@db.test/app", "example/password", "db.test/app"},
		{"DSN quoted", "host=db.test user=alice password='example password' dbname=app", "example password", "dbname=app"},
		{"DSN escaped", `user=alice password='example\'password' dbname=app`, "password'", "dbname=app"},
		{"DSN doubled quote", "user=alice password='example''password' dbname=app", "example", "dbname=app"},
		{"query", "https://api.test/path?access_token=example-token&limit=10", "example-token", "&limit=10"},
		{"JSON", `{"password":"example-password","name":"alice"}`, "example-password", `"name":"alice"`},
		{"env", "APP_API_KEY=example-key", "example-key", "APP_API_KEY="},
		{"webhook", "webhook_url=https://hooks.test/services/example-hook retries=3", "example-hook", "retries=3"},
		{"passcode", "passcode: example-code, name: alice", "example-code", "name: alice"},
		{"signed URL", "https://blobs.test/a?X-Amz-Signature=example-signature&X-Amz-Expires=60", "example-signature", "X-Amz-Expires=60"},
		{"SAS URL", "https://account.blob.test/backups?sp=rw&sig=example-signature", "example-signature", "sp=rw&sig="},
		{"short bearer", "Authorization: Bearer abc", "abc", "Authorization: Bearer "},
		{"basic", "Proxy-Authorization: Basic YWxpY2U6cGFzc3dvcmQ=", "YWxpY2U6cGFzc3dvcmQ=", "Basic "},
		{"PEM", "start\n-----BEGIN PRIVATE KEY-----\nexample-key\n-----END PRIVATE KEY-----\nend", "example-key", "\nend"},
		{"truncated PEM", "-----BEGIN PRIVATE KEY-----\nexample-key", "example-key", "[REDACTED]"},
		{"JWT", "value=eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiJhbGljZSJ9.c2lnbmF0dXJl", "eyJzdWIiOiJhbGljZSJ9", "value="},
	}
	return examples
}
