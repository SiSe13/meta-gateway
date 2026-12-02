package webdavsync

import (
	"testing"

	"github.com/lan/meta-gateway/internal/crypto"
	"github.com/lan/meta-gateway/internal/store"
)

type memoryWebDAVSettings struct{ row *store.WebDAVSettings }

func (m *memoryWebDAVSettings) Get() (*store.WebDAVSettings, error) {
	if m.row == nil {
		return &store.WebDAVSettings{CronExpr: "0 */6 * * *"}, nil
	}
	copyRow := *m.row
	return &copyRow, nil
}

func (m *memoryWebDAVSettings) Save(row *store.WebDAVSettings) error {
	copyRow := *row
	m.row = &copyRow
	return nil
}

func TestExplicitDisabledWebDAVOverrideDisarmsScheduler(t *testing.T) {
	enc, err := crypto.New("webdav-settings-test-key")
	if err != nil {
		t.Fatal(err)
	}
	settings := &memoryWebDAVSettings{}
	service := NewServiceWithSettings(Config{
		UploadEnabled: true, UploadURL: "https://dav.example", UploadUsername: "u", UploadPassword: "p",
		UploadCron: "0 */6 * * *",
	}, &Client{}, &fakeImporter{}, settings, enc)
	scheduler, err := NewScheduler(UploadRunner(service), "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.AttachSchedulers(nil, scheduler); err != nil {
		t.Fatal(err)
	}
	defer scheduler.Stop(t.Context())
	if !scheduler.Armed() || !service.Status().SchedulerArmed {
		t.Fatal("environment configuration should arm scheduler")
	}
	view, err := service.UpdateSettings(SettingsUpdate{
		UploadEnabled:             false,
		ClearUploadPassword:       true,
		ClearUploadBackupPassword: true,
		UploadCron:                "off",
	})
	if err != nil {
		t.Fatal(err)
	}
	if view.Source != "database" || view.UploadEnabled || view.SchedulerArmed || scheduler.Armed() {
		t.Fatalf("explicit disabled override not applied: view=%+v armed=%v", view, scheduler.Armed())
	}
	if settings.row == nil || !settings.row.HasOverride {
		t.Fatal("settings save must persist HasOverride")
	}
}

func TestWebDAVSettingsRollbackWhenSchedulerStopped(t *testing.T) {
	enc, err := crypto.New("webdav-settings-rollback-key")
	if err != nil {
		t.Fatal(err)
	}
	settings := &memoryWebDAVSettings{}
	service := NewServiceWithSettings(Config{
		Enabled: true, URL: "https://dav.example", Username: "env-user", Password: "env-password",
		CronExpr: "0 */6 * * *",
	}, &Client{}, &fakeImporter{}, settings, enc)
	scheduler, err := NewScheduler(service, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.AttachScheduler(scheduler); err != nil {
		t.Fatal(err)
	}
	if err := scheduler.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}

	if _, err := service.UpdateSettings(SettingsUpdate{
		Enabled:  true,
		URL:      "https://other.example",
		Username: "db-user",
		Password: "db-password",
		CronExpr: "5 * * * *",
	}); err == nil {
		t.Fatal("expected stopped scheduler to reject settings update")
	}
	if settings.row == nil || settings.row.HasOverride {
		t.Fatalf("durable settings were not rolled back: %+v", settings.row)
	}
	view, err := service.SettingsView()
	if err != nil {
		t.Fatal(err)
	}
	if view.Source != "env" || view.URL != "https://dav.example" || view.Username != "env-user" || view.SchedulerArmed {
		t.Fatalf("runtime settings were not rolled back: %+v", view)
	}
}

func TestWebDAVSettingsSharedConnectionUsesOneCredentialSet(t *testing.T) {
	enc, err := crypto.New("webdav-settings-shared-key")
	if err != nil {
		t.Fatal(err)
	}
	settings := &memoryWebDAVSettings{row: &store.WebDAVSettings{
		URL:                     "https://legacy.example/dav/",
		Username:                "legacy-user",
		PasswordEnc:             mustEncryptSecret(t, enc, "legacy-password"),
		BackupPasswordEnc:       mustEncryptSecret(t, enc, "legacy-unlock"),
		UploadURL:               "https://cloud.example/dav/",
		UploadUsername:          "cloud-user",
		UploadPasswordEnc:       mustEncryptSecret(t, enc, "cloud-password"),
		UploadBackupPasswordEnc: mustEncryptSecret(t, enc, "cloud-unlock"),
		UploadCron:              "0 */12 * * *",
	}}
	service := NewServiceWithSettings(Config{}, &Client{}, &fakeImporter{}, settings, enc)
	downloadScheduler, err := NewScheduler(DownloadRunner(service), "", nil)
	if err != nil {
		t.Fatal(err)
	}
	uploadScheduler, err := NewScheduler(UploadRunner(service), "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.AttachSchedulers(downloadScheduler, uploadScheduler); err != nil {
		t.Fatal(err)
	}
	defer downloadScheduler.Stop(t.Context())
	defer uploadScheduler.Stop(t.Context())

	view, err := service.UpdateSettings(SettingsUpdate{
		SharedConnection: true,
		UploadEnabled:    true,
		URL:              "https://cloud.example/dav/",
		UploadURL:        "https://cloud.example/dav/",
		Username:         "cloud-user",
		UploadUsername:   "cloud-user",
		UploadCron:       "0 */6 * * *",
	})
	if err != nil {
		t.Fatal(err)
	}
	if view.URL != "https://cloud.example/dav/" || view.UploadURL != view.URL ||
		view.Username != "cloud-user" || view.UploadUsername != view.Username {
		t.Fatalf("shared connection mismatch: %+v", view)
	}
	if view.Enabled || view.DownloadSchedulerArmed || !view.UploadSchedulerArmed {
		t.Fatalf("scheduled tasks should export only: %+v", view)
	}
	legacyPassword, err := enc.Decrypt(settings.row.PasswordEnc)
	if err != nil {
		t.Fatal(err)
	}
	cloudPassword, err := enc.Decrypt(settings.row.UploadPasswordEnc)
	if err != nil {
		t.Fatal(err)
	}
	if string(legacyPassword) != "cloud-password" || string(cloudPassword) != "cloud-password" {
		t.Fatal("shared WebDAV credentials were not persisted in both compatibility columns")
	}
}

// TestWebDAVSettingsViewKeepsAAHAndCloudConnectionsSeparate verifies the two form sections
// receive only their own saved addresses and credential-presence flags.
func TestWebDAVSettingsViewKeepsAAHAndCloudConnectionsSeparate(t *testing.T) {
	enc, err := crypto.New("webdav-settings-separate-key")
	if err != nil {
		t.Fatal(err)
	}
	settings := &memoryWebDAVSettings{row: &store.WebDAVSettings{
		URL:                     "https://aah.example/dav/",
		Username:                "aah-user",
		PasswordEnc:             mustEncryptSecret(t, enc, "aah-password"),
		BackupPasswordEnc:       mustEncryptSecret(t, enc, "aah-unlock"),
		UploadURL:               "https://cloud.example/dav/",
		UploadUsername:          "cloud-user",
		UploadPasswordEnc:       mustEncryptSecret(t, enc, "cloud-password"),
		UploadBackupPasswordEnc: mustEncryptSecret(t, enc, "cloud-unlock"),
		UploadCron:              "off",
	}}
	service := NewServiceWithSettings(Config{}, &Client{}, &fakeImporter{}, settings, enc)

	view, err := service.SettingsView()
	if err != nil {
		t.Fatal(err)
	}
	if view.URL != "https://aah.example/dav/" || view.Username != "aah-user" ||
		!view.HasPassword || !view.HasBackupPassword {
		t.Fatalf("AAH connection was not kept separate: %+v", view)
	}
	if view.UploadURL != "https://cloud.example/dav/" || view.UploadUsername != "cloud-user" ||
		!view.HasUploadPassword || !view.HasUploadBackupPassword {
		t.Fatalf("cloud backup connection was not kept separate: %+v", view)
	}
}

func mustEncryptSecret(t *testing.T, enc *crypto.Encrypter, value string) string {
	t.Helper()
	encrypted, err := enc.Encrypt([]byte(value))
	if err != nil {
		t.Fatal(err)
	}
	return encrypted
}
