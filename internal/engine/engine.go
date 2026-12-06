package engine

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"servitor/internal/config"
	"servitor/internal/kernel"
	"servitor/internal/model"
	"servitor/internal/release"
	"servitor/internal/state"
)

type Runner interface {
	Run(context.Context, string, []string, []string, string) ([]byte, error)
}

type OSRunner struct{}

var immutableImagePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/-]*@sha256:[a-f0-9]{64}$`)
var localImageIDPattern = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)

func immutableImageReference(value string) bool { return immutableImagePattern.MatchString(value) }

type boundedCommandOutput struct {
	mu       sync.Mutex
	data     []byte
	exceeded bool
}

func (output *boundedCommandOutput) Write(value []byte) (int, error) {
	output.mu.Lock()
	defer output.mu.Unlock()
	remaining := 1024*1024 - len(output.data)
	if len(value) > remaining {
		output.exceeded = true
	}
	output.data = append(output.data, value[:min(len(value), remaining)]...)
	// Drain the rest without retaining it; never leave a child blocked on stdout.
	return len(value), nil
}

func (OSRunner) Run(ctx context.Context, name string, args, environment []string, directory string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	command := exec.CommandContext(ctx, name, args...)
	command.Dir = directory
	command.Env = append(os.Environ(), environment...)
	command.WaitDelay = 5 * time.Second
	output := &boundedCommandOutput{}
	command.Stdout, command.Stderr = output, output
	err := command.Run()
	if output.exceeded {
		return nil, errors.New("host command output exceeded 1 MiB")
	}
	return output.data, err
}

type Engine struct {
	runtime          config.Runtime
	store            *state.Store
	runner           Runner
	loadRegister     func(string, string, string, time.Duration) (kernel.Snapshot, error)
	resolveRelease   func(context.Context, string, string, string, string) (release.Resolved, error)
	checkHealthFn    func(context.Context, string) error
	checkVersionFn   func(context.Context, string, string) error
	restoreBackupFn  func(context.Context, config.HeadConfig, string) error
	chownBackupFn    func(string, int, int) error
	mu               sync.Mutex
	busy             bool
	operationRelease func()
	volatile         map[string][]byte
}

func New(runtime config.Runtime, store *state.Store, runner Runner) *Engine {
	if runner == nil {
		runner = OSRunner{}
	}
	return &Engine{
		runtime:         runtime,
		store:           store,
		runner:          runner,
		loadRegister:    kernel.Load,
		resolveRelease:  release.Resolve,
		checkHealthFn:   checkHealth,
		checkVersionFn:  checkRunningVersion,
		restoreBackupFn: restoreBackup,
		chownBackupFn:   os.Chown,
		volatile:        make(map[string][]byte),
	}
}

func (e *Engine) SetTestBackupOwnership(chown func(string, int, int) error) {
	if chown != nil {
		e.chownBackupFn = chown
	}
}

func (e *Engine) SetTestHostOperations(
	check func(context.Context, string) error,
	restore func(context.Context, config.HeadConfig, string) error,
) {
	if check != nil {
		e.checkHealthFn = check
		e.checkVersionFn = func(context.Context, string, string) error { return nil }
	}
	if restore != nil {
		e.restoreBackupFn = restore
	}
}

func (e *Engine) SetTestDependencies(
	loadRegister func(string, string, string, time.Duration) (kernel.Snapshot, error),
	resolveRelease func(context.Context, string, string, string, string) (release.Resolved, error),
) {
	if loadRegister != nil {
		e.loadRegister = loadRegister
	}
	if resolveRelease != nil {
		e.resolveRelease = resolveRelease
	}
}

func (e *Engine) Start(request model.UpdateRequest) (model.Job, error) {
	if request.RequestID == "" || request.HeadID == "" || request.Service == "" {
		return model.Job{}, errors.New("request_id, head_id and service are required")
	}
	if previous, ok := e.store.ByRequestID(request.RequestID); ok {
		versionMismatch := previous.Version != request.Version
		if previous.RequestedVersion != nil {
			versionMismatch = *previous.RequestedVersion != request.Version
		}
		if previous.HeadID != request.HeadID || previous.Service != request.Service || versionMismatch ||
			(request.Service == "mastermind" && (previous.BackupSpoolID != request.Backup.SpoolID || previous.PreparationID != request.PreparationID)) ||
			(request.Service != "mastermind" && previous.BackupSHA256 != request.Backup.SHA256) {
			return model.Job{}, errors.New("request id is already in use")
		}
		return previous, nil
	}
	head, err := config.LoadHead(e.runtime, request.HeadID)
	if err != nil {
		return model.Job{}, err
	}
	if head.Service != request.Service {
		return model.Job{}, fmt.Errorf("head %q is registered for service %q", request.HeadID, head.Service)
	}
	if request.Service == "mastermind" {
		if e.runtime.DryRun {
			return model.Job{}, errors.New("Mastermind Apply is disabled in dry-run mode")
		}
		if err := validateMastermindHead(head); err != nil {
			return model.Job{}, err
		}
		if !mastermindRequestID.MatchString(request.RequestID) {
			return model.Job{}, errors.New("Mastermind request ID must be 32 hexadecimal characters")
		}
		if _, err := e.mastermindPreparation(request.HeadID, request.RequestID, request.Version, request.PreparationID); err != nil {
			return model.Job{}, err
		}
	}
	var backupBytes []byte
	if request.Backup.SpoolID != "" {
		if request.Service != "mastermind" || request.Backup.DataBase64 != "" || request.Backup.Filename != "" || request.Backup.SHA256 != "" || request.Backup.RestoreURL != "" {
			return model.Job{}, errors.New("Mastermind Apply accepts only its sealed backup spool ID")
		}
	} else {
		if request.Service == "mastermind" {
			return model.Job{}, errors.New("Mastermind requires the streaming backup spool contract")
		}
		backupBytes, err = decodeBackup(request.Backup)
		if err != nil {
			return model.Job{}, err
		}
	}
	defer clear(backupBytes)
	releaseOperation, err := e.store.BeginOperation("")
	if err != nil {
		return model.Job{}, err
	}
	e.mu.Lock()
	if e.busy {
		e.mu.Unlock()
		releaseOperation()
		return model.Job{}, errors.New("another update is already running on this VPS")
	}
	e.busy = true
	e.operationRelease = releaseOperation
	e.mu.Unlock()

	now := time.Now().UTC()
	requestedVersion := request.Version
	job := model.Job{
		ID:               fmt.Sprintf("%d-%x", now.Unix(), sha256.Sum256([]byte(request.RequestID))),
		RequestID:        request.RequestID,
		HeadID:           request.HeadID,
		Service:          request.Service,
		RequestedVersion: &requestedVersion,
		PreparationID:    request.PreparationID,
		Version:          request.Version,
		State:            "REQUESTED",
		CreatedAt:        now,
		UpdatedAt:        now,
	}
	if len(job.ID) > 48 {
		job.ID = job.ID[:48]
	}
	job.RecoveryMode = "operator-copy"
	job.RollbackAvailable = false
	if request.Backup.SpoolID != "" {
		sum := sha256.Sum256([]byte(request.HeadID + ":" + request.RequestID))
		job.ID = "spool-" + hex.EncodeToString(sum[:])[:40]
		path, claimErr := e.store.ClaimSpool(request.HeadID, request.RequestID, request.Backup.SpoolID, job.ID)
		if claimErr != nil {
			e.releaseLock()
			return model.Job{}, claimErr
		}
		job.BackupPath, job.BackupSpoolID = path, request.Backup.SpoolID
		item, _, verifyErr := e.store.ValidatedSpool(request.HeadID, request.RequestID, request.Backup.SpoolID)
		if verifyErr != nil {
			e.releaseLock()
			return model.Job{}, verifyErr
		}
		job.BackupSHA256, job.BackupFilename = item.SHA256, item.Filename
	} else {
		job.BackupSHA256, job.BackupFilename = request.Backup.SHA256, request.Backup.Filename
		e.mu.Lock()
		e.volatile[job.ID] = append([]byte(nil), backupBytes...)
		e.mu.Unlock()
	}
	if err := e.store.Save(job); err != nil {
		e.clearVolatile(job.ID)
		e.releaseLock()
		return model.Job{}, err
	}
	go e.run(job, head)
	return job, nil
}

func decodeBackup(backup model.Backup) ([]byte, error) {
	if backup.Filename == "" || backup.SHA256 == "" || backup.DataBase64 == "" {
		return nil, errors.New("a downloaded, checksummed backup is required")
	}
	body, err := base64.StdEncoding.DecodeString(backup.DataBase64)
	if err != nil || len(body) == 0 || len(body) > 128*1024*1024 {
		return nil, errors.New("backup data is invalid or exceeds 128 MB")
	}
	sum := sha256.Sum256(body)
	expected := strings.ToLower(strings.TrimPrefix(backup.SHA256, "sha256:"))
	if hex.EncodeToString(sum[:]) != expected {
		return nil, errors.New("backup checksum mismatch")
	}
	return body, nil
}

func (e *Engine) operationTimeout(service string) time.Duration {
	if service == "mastermind" {
		return time.Hour
	}
	timeout := time.Duration(e.runtime.CommandTimeoutSec) * time.Second
	if service == "saturn" && timeout < 10*time.Minute {
		return 10 * time.Minute
	}
	return timeout
}

func (e *Engine) run(job model.Job, head config.HeadConfig) {
	defer e.releaseLock()
	defer e.clearVolatile(job.ID)
	if job.BackupSpoolID != "" {
		defer e.store.ReleaseSpool(job.HeadID, job.BackupSpoolID, job.ID)
	}
	ctx, cancel := context.WithTimeout(context.Background(), e.operationTimeout(job.Service))
	defer cancel()
	update := func(stateName, message string) {
		job.State = stateName
		job.Message = message
		job.UpdatedAt = time.Now().UTC()
		_ = e.store.Save(job)
	}
	fail := func(err error) {
		finalState, message := "FAILED", err.Error()
		if job.PreviousImage != "" && job.MutationStarted {
			update("ROLLING_BACK", message)
			rollbackCtx, cancelRollback := context.WithTimeout(context.Background(), e.operationTimeout(job.Service))
			rollbackErr := e.rollback(rollbackCtx, &job, head)
			cancelRollback()
			if rollbackErr != nil {
				finalState, message = "ROLLBACK_FAILED", fmt.Sprintf("update failed: %s; rollback failed: %s", err, rollbackErr)
			} else {
				finalState = "ROLLED_BACK"
			}
		}
		finished := time.Now().UTC()
		job.State, job.Message, job.UpdatedAt, job.FinishedAt = finalState, message, finished, &finished
		_ = e.store.Save(job)
		e.prune()
	}
	update("BACKUP_VERIFIED", "saved backup checksum verified")
	snapshot, err := e.loadRegister(head.KernelURL, head.KernelServiceToken, head.KernelCachePath, 5*time.Second)
	if err != nil {
		fail(err)
		return
	}
	repositoryURL, err := kernel.String(snapshot, "repositories."+job.Service+".url")
	if err != nil {
		fail(err)
		return
	}
	stagingDir := filepath.Join(e.runtime.StateDir, "staging", job.ID)
	defer os.RemoveAll(stagingDir)
	resolved, err := e.resolveRelease(ctx, repositoryURL, job.Service, job.Version, stagingDir)
	if err != nil {
		fail(err)
		return
	}
	if !release.SupportsMinimum(e.runtime.UpdaterVersion, resolved.Manifest.MinimumUpdaterVersion) {
		fail(fmt.Errorf(
			"release requires updater %s or newer; installed version is %s",
			resolved.Manifest.MinimumUpdaterVersion,
			e.runtime.UpdaterVersion,
		))
		return
	}
	if !release.Upgrade(resolved.Manifest.Version, head.CurrentVersion) {
		fail(errors.New("installation requires a newer stable release; use rollback for recovery"))
		return
	}
	job.Version = resolved.Manifest.Version
	if job.Service == "mastermind" {
		if err := e.applyMastermind(ctx, &job, head, resolved, update); err != nil {
			fail(err)
			return
		}
		finished := time.Now().UTC()
		job.State = "COMPLETED"
		job.Message = "Mastermind component group and data passed functional acceptance"
		job.UpdatedAt = finished
		job.FinishedAt = &finished
		if err := e.store.Save(job); err != nil {
			fail(err)
			return
		}
		e.prune()
		return
	}
	deployment, err := readDeployment(resolved.ComposePath, job.Service)
	if err != nil {
		fail(err)
		return
	}
	if err := prepareHeadEnvironment(head, deployment); err != nil {
		fail(err)
		return
	}
	update("ARTIFACT_VERIFIED", "release manifest, checksums and immutable image digest verified")
	if e.runtime.DryRun {
		job.State, job.Message = "COMPLETED", "dry-run completed without changing the host"
		finished := time.Now().UTC()
		job.FinishedAt = &finished
		_ = e.store.Save(job)
		e.prune()
		return
	}
	if output, err := e.runner.Run(ctx, "docker", []string{"inspect", "--format", "{{.Config.Image}}", head.ContainerName}, nil, head.ProjectDir); err != nil {
		fail(fmt.Errorf("cannot inspect current image: %s", strings.TrimSpace(string(output))))
		return
	} else {
		job.PreviousImage = strings.TrimSpace(string(output))
		// The container's Config.Image may be only a local image ID. Record an
		// independently pullable reference only when the signed deployment's
		// current environment names that exact running image.
		if values, parseErr := config.ParseEnvFile(head.EnvFile); parseErr == nil {
			ref := strings.TrimSpace(values[head.ImageVariable])
			if immutableImageReference(ref) {
				if ref == job.PreviousImage {
					job.PreviousImagePull = ref
				} else if localImageIDPattern.MatchString(job.PreviousImage) {
					if output, inspectErr := e.runner.Run(ctx, "docker", []string{"image", "inspect", "--format", "{{.Id}}", ref}, nil, head.ProjectDir); inspectErr == nil && strings.TrimSpace(string(output)) == job.PreviousImage {
						job.PreviousImagePull = ref
					}
				}
			}
		}
		job.PreviousVersion = head.CurrentVersion
		_ = e.store.Save(job)
	}
	nextImage := resolved.Manifest.Image.Reference + "@" + resolved.Manifest.Image.Digest
	if (job.Service == "laboratory" && resolved.Manifest.RollbackRestore == "laboratory-offline-v1") || (job.Service == "saturn" && resolved.Manifest.RollbackRestore == "saturn-offline-v1") {
		job.RecoveryImage = nextImage
		if err := e.store.Save(job); err != nil {
			fail(err)
			return
		}
	}
	if job.Service == "saturn" {
		values, err := config.ParseEnvFile(head.EnvFile)
		if err != nil {
			fail(err)
			return
		}
		job.PreviousWebImage = values["VAULT_WEB_IMAGE"]
		if job.PreviousWebImage == "" {
			fail(errors.New("previous Saturn web image is unavailable"))
			return
		}
		_ = e.store.Save(job)
		if _, err := e.runner.Run(ctx, "docker", []string{"pull", resolved.Manifest.WebImage}, nil, head.ProjectDir); err != nil {
			fail(errors.New("Saturn web image pull failed"))
			return
		}
	}
	update("PULLING", "pulling immutable image")
	if output, err := e.runner.Run(ctx, "docker", []string{"pull", nextImage}, nil, head.ProjectDir); err != nil {
		fail(fmt.Errorf("image pull failed: %s", strings.TrimSpace(string(output))))
		return
	}
	values := map[string]string{
		head.ImageVariable:   nextImage,
		head.VersionVariable: resolved.Manifest.Version,
	}
	if job.Service == "saturn" {
		values["VAULT_WEB_IMAGE"] = resolved.Manifest.WebImage
	}
	job.DeploymentSnapshot = filepath.Join(e.runtime.StateDir, "deployments", job.ID, "deployment.json")
	if err := os.MkdirAll(filepath.Dir(job.DeploymentSnapshot), 0700); err != nil {
		fail(err)
		return
	}
	if err := snapshotDeployment(head, deployment, job.DeploymentSnapshot); err != nil {
		fail(err)
		return
	}
	if err := preflightDeploymentWritable(head, deployment); err != nil {
		fail(err)
		return
	}
	job.RollbackAvailable = true
	previousGeneration := []string{job.PreviousImage}
	if job.PreviousWebImage != "" {
		previousGeneration = append(previousGeneration, job.PreviousWebImage)
	}
	if err := e.store.SaveImageGeneration(head.ID, previousGeneration); err != nil {
		fail(errors.New("cannot preserve the previous image generation"))
		return
	}
	job.MutationStarted = true
	if err := e.store.Save(job); err != nil {
		fail(err)
		return
	}
	if err := applyDeployment(head, deployment); err != nil {
		fail(err)
		return
	}
	if err := setEnvValues(head.EnvFile, values); err != nil {
		fail(err)
		return
	}
	update("APPLYING", "replacing the target container without deleting volumes")
	if output, err := e.composeUp(ctx, head); err != nil {
		fail(fmt.Errorf("container replacement failed: %s", strings.TrimSpace(string(output))))
		return
	}
	update("HEALTH_CHECK", "checking local and public endpoints")
	if err := e.checkHeadHealth(ctx, head, head.LocalHealthURL); err != nil {
		fail(err)
		return
	}
	if head.PublicHealthURL != "" {
		if err := e.checkHeadHealth(ctx, head, head.PublicHealthURL); err != nil {
			fail(err)
			return
		}
	}
	if err := e.checkHeadVersion(ctx, head, resolved.Manifest.Version, nextImage); err != nil {
		fail(err)
		return
	}
	job.InstalledImage = nextImage
	job.InstalledVersion = resolved.Manifest.Version
	job.State, job.Message = "COMPLETED", "update completed"
	finished := time.Now().UTC()
	job.FinishedAt = &finished
	_ = e.store.Save(job)
	e.prune()
}

func (e *Engine) composeUp(ctx context.Context, head config.HeadConfig) ([]byte, error) {
	if head.Service == "saturn" {
		base := []string{"compose", "--env-file", head.EnvFile, "-f", filepath.Join(head.ProjectDir, head.ComposeFile)}
		if output, err := e.runner.Run(ctx, "docker", append(append([]string{}, base...), "stop", "api", "worker", "web"), nil, head.ProjectDir); err != nil {
			return output, err
		}
		if output, err := e.runner.Run(ctx, "docker", append(append([]string{}, base...), "run", "--rm", "--no-deps", "migrate"), nil, head.ProjectDir); err != nil {
			return output, err
		}
		return e.runner.Run(ctx, "docker", append(base, "up", "-d", "--no-deps", "api", "worker", "web"), nil, head.ProjectDir)
	}
	return e.runner.Run(ctx, "docker", []string{
		"compose", "--env-file", head.EnvFile,
		"-f", filepath.Join(head.ProjectDir, head.ComposeFile),
		"up", "-d", "--no-deps", head.ComposeService,
	}, nil, head.ProjectDir)
}

func (e *Engine) rollback(ctx context.Context, job *model.Job, head config.HeadConfig) error {
	if err := e.ensureRollbackImages(ctx, *job, head); err != nil {
		return err
	}
	currentValues, err := config.ParseEnvFile(head.EnvFile)
	if err != nil {
		return err
	}
	current := []string{currentValues[head.ImageVariable]}
	if head.Service == "saturn" {
		current = append(current, currentValues["VAULT_WEB_IMAGE"])
	}
	if head.Service == "mastermind" {
		current = []string{currentValues["MASTERMIND_CORE_IMAGE"], currentValues["MASTERMIND_RUNTIME_IMAGE"], currentValues["MASTERMIND_WORKER_IMAGE"]}
	}
	if err := e.store.SaveImageGeneration(head.ID, current); err != nil {
		return errors.New("cannot preserve the current image generation before rollback")
	}
	if head.Service == "mastermind" {
		return e.rollbackMastermind(ctx, job, head)
	}
	if job.RecoveryMode == "operator-copy" {
		filename, cleanup, err := e.recoveryFile(job.ID)
		if err != nil {
			return err
		}
		defer cleanup()
		copy := *job
		copy.BackupPath = filename
		job = &copy
	}
	offlineRestore := head.Service == "laboratory" && job.RecoveryImage != ""
	if offlineRestore {
		if err := e.restoreLaboratoryOffline(ctx, head, *job); err != nil {
			return err
		}
	}
	if err := restoreDeployment(head, job.DeploymentSnapshot); err != nil {
		return err
	}
	if job.PreviousImage == "" {
		return errors.New("previous image is unavailable")
	}
	if job.PreviousVersion == "" {
		return errors.New("previous service version is unavailable")
	}
	values := map[string]string{
		head.ImageVariable:   job.PreviousImage,
		head.VersionVariable: job.PreviousVersion,
	}
	if head.Service == "saturn" {
		values["VAULT_WEB_IMAGE"] = job.PreviousWebImage
	}
	if err := setEnvValues(head.EnvFile, values); err != nil {
		return err
	}
	if head.Service == "saturn" {
		base := []string{"compose", "--env-file", head.EnvFile, "-f", filepath.Join(head.ProjectDir, head.ComposeFile)}
		// The enclosing host backup directory remains root-only; only the bind-mounted file is readable by Saturn's fixed runtime uid.
		if err := e.chownBackupFn(job.BackupPath, 1000, 1000); err != nil {
			return err
		}
		if _, err := e.runner.Run(ctx, "docker", append(append([]string{}, base...), "stop", "api", "worker", "web"), nil, head.ProjectDir); err != nil {
			return err
		}
		// Restore before starting the older application against the database.
		// Older Saturn images also create a pre-restore ZIP. Keep all recovery
		// scratch in container tmpfs so both generations leave no retained archive.
		scratch, cleanup, err := recoveryDirectory()
		if err != nil {
			return err
		}
		defer cleanup()
		if err = e.chownBackupFn(scratch, 1000, 1000); err != nil {
			return err
		}
		restoreCommand := "restore-replace"
		var restoreEnvironment []string
		if job.RecoveryImage != "" {
			restoreCommand = "restore-rollback"
			restoreEnvironment = []string{head.ImageVariable + "=" + job.RecoveryImage}
		}
		args := append(base, "run", "--rm", "--no-deps", "--user", "1000:1000", "-e", "RECOVERY_ARCHIVE_DIR=/recovery-work/archives", "-e", "RECOVERY_SPOOL_DIR=/recovery-work/spool", "-v", scratch+":/recovery-work", "-v", job.BackupPath+":/recovery/rollback.zip:ro", "api", "node", "/app/scripts/recovery-cli.mjs", restoreCommand, "/recovery/rollback.zip", "--confirm-replace")
		if _, err := e.runner.Run(ctx, "docker", args, restoreEnvironment, head.ProjectDir); err != nil {
			return fmt.Errorf("Saturn snapshot rollback failed: %w", err)
		}
	}
	if output, err := e.composeUp(ctx, head); err != nil {
		return fmt.Errorf("previous container failed to start: %s", strings.TrimSpace(string(output)))
	}
	if err := e.checkHeadHealth(ctx, head, head.LocalHealthURL); err != nil {
		return err
	}
	if err := e.checkHeadVersion(ctx, head, job.PreviousVersion, job.PreviousImage); err != nil {
		return err
	}
	if head.RestoreURL != "" && head.Service != "saturn" && !offlineRestore {
		if err := e.restoreBackupFn(ctx, head, job.BackupPath); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) restoreLaboratoryOffline(ctx context.Context, head config.HeadConfig, job model.Job) error {
	if err := e.chownBackupFn(job.BackupPath, 1000, 1000); err != nil {
		return err
	}
	base := []string{"compose", "--env-file", head.EnvFile, "-f", filepath.Join(head.ProjectDir, head.ComposeFile)}
	if _, err := e.runner.Run(ctx, "docker", append(append([]string{}, base...), "stop", head.ComposeService), nil, head.ProjectDir); err != nil {
		return errors.New("cannot stop Laboratory before offline restore")
	}
	args := append(base, "run", "--rm", "--no-deps", "-v", job.BackupPath+":/recovery/backup.zip:ro", "--entrypoint", "node", head.ComposeService, "/app/services/api/src/restore-cli.js", "/recovery/backup.zip", "--confirm-replace")
	if output, err := e.runner.Run(ctx, "docker", args, []string{head.ImageVariable + "=" + job.RecoveryImage}, head.ProjectDir); err != nil {
		return fmt.Errorf("Laboratory offline restore failed: %s", strings.TrimSpace(string(output)))
	}
	return nil
}

func (e *Engine) Rollback(jobID string) (model.Job, error) {
	job, ok := e.store.Get(jobID)
	if !ok {
		return model.Job{}, errors.New("job not found")
	}
	if job.PreviousImage == "" || !job.RollbackAvailable {
		return model.Job{}, errors.New("rollback is unavailable for this job")
	}
	if job.RecoveryMode == "operator-copy" && job.Service != "mastermind" && !e.hasVolatile(job.ID) {
		return model.Job{}, errors.New("upload the saved pre-update ZIP to restore this version")
	}
	if job.Service == "mastermind" && job.State == "COMPLETED" {
		return model.Job{}, errors.New("a completed Mastermind update requires a fresh Core rollback barrier")
	}
	if job.Service == "mastermind" {
		item, path, err := e.store.ValidatedSpool(job.HeadID, job.RequestID, job.BackupSpoolID)
		if err != nil || path != job.BackupPath || item.SHA256 != job.BackupSHA256 {
			return model.Job{}, errors.New("upload the saved pre-update ZIP before group recovery")
		}
	}
	head, err := config.LoadHead(e.runtime, job.HeadID)
	if err != nil {
		return model.Job{}, err
	}
	releaseOperation, err := e.store.BeginOperation(job.ID)
	if err != nil {
		return model.Job{}, err
	}
	e.mu.Lock()
	if e.busy {
		e.mu.Unlock()
		releaseOperation()
		return model.Job{}, errors.New("another update is already running on this VPS")
	}
	e.busy = true
	e.operationRelease = releaseOperation
	e.mu.Unlock()
	job.State = "ROLLING_BACK"
	job.RecoveryPending = false
	job.FinishedAt = nil
	job.UpdatedAt = time.Now().UTC()
	_ = e.store.Save(job)
	go func() {
		defer e.releaseLock()
		defer e.clearVolatile(job.ID)
		if job.BackupSpoolID != "" {
			defer e.store.ReleaseSpool(job.HeadID, job.BackupSpoolID, job.ID)
		}
		ctx, cancel := context.WithTimeout(context.Background(), e.operationTimeout(job.Service))
		defer cancel()
		if err := e.rollback(ctx, &job, head); err != nil {
			job.State, job.Message = "ROLLBACK_FAILED", err.Error()
		} else {
			job.State, job.Message = "ROLLED_BACK", "manual rollback completed"
		}
		now := time.Now().UTC()
		job.UpdatedAt, job.FinishedAt = now, &now
		_ = e.store.Save(job)
		e.prune()
	}()
	return job, nil
}

func (e *Engine) prune() {
	if e.runtime.MaxRetainedJobs <= 0 || e.runtime.RetentionDays <= 0 {
		return
	}
	_ = e.store.Prune(
		e.runtime.MaxRetainedJobs,
		time.Now().UTC().Add(-time.Duration(e.runtime.RetentionDays)*24*time.Hour),
	)
}

func (e *Engine) releaseLock() {
	e.mu.Lock()
	if e.operationRelease != nil {
		e.operationRelease()
		e.operationRelease = nil
	}
	e.busy = false
	e.mu.Unlock()
}

func (e *Engine) Busy() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.busy
}

func setEnvValues(path string, updates map[string]string) error {
	if len(updates) == 0 {
		return errors.New("environment update is empty")
	}
	for key, value := range updates {
		if key == "" || strings.ContainsAny(key, "=\r\n") || strings.ContainsAny(value, "\r\n") {
			return errors.New("environment update is invalid")
		}
	}
	body, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	lines := strings.Split(strings.ReplaceAll(string(body), "\r\n", "\n"), "\n")
	replaced := map[string]bool{}
	for index, line := range lines {
		for key, value := range updates {
			if strings.HasPrefix(line, key+"=") {
				lines[index] = key + "=" + value
				replaced[key] = true
				break
			}
		}
	}
	for key, value := range updates {
		if !replaced[key] {
			lines = append(lines, key+"="+value)
		}
	}
	temporary := path + ".updater.tmp"
	if err := os.WriteFile(temporary, []byte(strings.Join(lines, "\n")), 0o600); err != nil {
		return err
	}
	return os.Rename(temporary, path)
}

func (e *Engine) checkHeadHealth(ctx context.Context, head config.HeadConfig, rawURL string) error {
	window := 30 * time.Second
	if head.Service == "saturn" {
		// Saturn starts its API, worker and web together after an offline
		// migration. Its Compose health checks allow up to 195 seconds for
		// readiness; a 24-second updater probe can roll back healthy images.
		window = 195 * time.Second
	}
	healthCtx, cancel := context.WithTimeout(ctx, window)
	defer cancel()
	return e.checkHealthFn(healthCtx, rawURL)
}

func checkHealth(ctx context.Context, rawURL string) error {
	return pollHealth(ctx, rawURL, 2*time.Second)
}

func pollHealth(ctx context.Context, rawURL string, interval time.Duration) error {
	parsed, err := url.Parse(rawURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" {
		return errors.New("health URL is invalid")
	}
	client := &http.Client{Timeout: 10 * time.Second}
	last := "no successful response"
	for {
		request, _ := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
		response, err := client.Do(request)
		if err == nil {
			body, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
			response.Body.Close()
			if response.StatusCode >= 200 && response.StatusCode < 300 {
				return nil
			}
			last = fmt.Sprintf("HTTP %d%s", response.StatusCode, safeHealthChecks(body))
		} else {
			if last == "no successful response" {
				last = "endpoint unreachable"
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("health check failed for %s (%s): %w", rawURL, last, ctx.Err())
		case <-time.After(interval):
		}
	}
}

// Only fixed readiness check names and bounded status codes enter a durable
// job. Never copy an arbitrary health response or dependency error into it.
func safeHealthChecks(body []byte) string {
	var response struct {
		Checks map[string]struct {
			State  string `json:"state"`
			Detail string `json:"detail"`
		} `json:"checks"`
	}
	if json.Unmarshal(body, &response) != nil {
		return ""
	}
	var checks []string
	for _, name := range []string{"database", "storage", "worker"} {
		check, ok := response.Checks[name]
		if !ok || check.State != "pass" && check.State != "fail" && check.State != "disabled" {
			continue
		}
		value := name + "=" + check.State
		if safeHealthCode(check.Detail) {
			value += ":" + check.Detail
		}
		checks = append(checks, value)
	}
	if len(checks) == 0 {
		return ""
	}
	return "; " + strings.Join(checks, ", ")
}

func safeHealthCode(value string) bool {
	if len(value) == 0 || len(value) > 64 {
		return false
	}
	for _, char := range value {
		if char != '_' && (char < 'a' || char > 'z') {
			return false
		}
	}
	return true
}

func restoreBackup(ctx context.Context, head config.HeadConfig, backupPath string) error {
	file, err := os.Open(backupPath)
	if err != nil {
		return err
	}
	defer file.Close()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	part, err := writer.CreateFormFile(head.RestoreField, filepath.Base(backupPath))
	if err != nil {
		return err
	}
	if _, err := io.Copy(part, file); err != nil {
		return err
	}
	if err := writer.Close(); err != nil {
		return err
	}
	request, _ := http.NewRequestWithContext(ctx, http.MethodPost, head.RestoreURL, &body)
	request.Header.Set("Content-Type", writer.FormDataContentType())
	request.Header.Set("X-Updater-Token", head.ControlToken)
	response, err := (&http.Client{Timeout: 60 * time.Second}).Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		content, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
		return fmt.Errorf("backup restore failed with HTTP %d: %s", response.StatusCode, strings.TrimSpace(string(content)))
	}
	return nil
}
