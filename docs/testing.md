# Testing and skipped tests

KERN's Go suite runs without external services where possible; database,
migration, and S3 live tests are explicitly gated by environment variables so
a plain `go test ./...` never truncates a developer's database or calls a live
object store.

## Local commands

Start a throwaway PostgreSQL 16 database (or point at an isolated scratch
database whose name contains `kern_test`), then export both DSNs:

```sh
docker run -d --name kern-test-pg --memory 768m \
  -e POSTGRES_USER=kern -e POSTGRES_PASSWORD=kern -e POSTGRES_DB=kern_test \
  -p 127.0.0.1:5432:5432 postgres:16-alpine

createdb -h 127.0.0.1 -U kern kern_test_mig   # or via psql in the container
export KERN_TEST_DATABASE_URL="postgres://kern:kern@127.0.0.1:5432/kern_test?sslmode=disable"
export KERN_TEST_MIGRATIONS_URL="postgres://kern:kern@127.0.0.1:5432/kern_test_mig?sslmode=disable"

go build ./... && go vet ./... && go test ./... -count=1
go test -race ./internal/api ./internal/archivex ./internal/orchestrator ./internal/runner ./internal/secrets -count=1
```

The store/API/orchestrator integration suites take a Postgres advisory lock so
parallel `go test` packages cannot truncate each other's scratch tables. The
migration suite applies every migration up, rolls the newest back down, and
re-applies it; it refuses any database whose name does not contain
`kern_test`.

Console and end-to-end commands:

```sh
cd apps/web
pnpm install --frozen-lockfile
pnpm lint --threads=1
pnpm format:check
pnpm test
pnpm build
pnpm test:e2e   # needs a live local kern-api + scratch Postgres (see e2e/helpers.ts)
```

## Skip policy

- A skipped DB/migration test counts as **not run** unless its required
  environment is genuinely unavailable; `docs/testing.md` records which tests
  ran in the last verified run and why the rest were skipped.
- A `t.Skip` that hides a failure on a supported platform is a bug, not a
  pass. Linux with GNU coreutils, git, `sh`, and a scratch Postgres is the
  reference environment; the tests below only skip when a real capability is
  absent.
- Never mark a task complete with skipped tests for the surface that changed;
  see `ROADMAP.md` exit criteria.

## Environment-gated skip inventory (verified 2026-12-25)

Two runs were executed on the same tree:

1. **Default suite** with both DSNs unset (`go test ./... -count=1 -json`):
   211 tests skipped, every one gated by an environment variable below.
2. **Scratch PostgreSQL 16** (`kern_test_console` and
   `kern_test_console_mig`): with `KERN_TEST_DATABASE_URL` and
   `KERN_TEST_MIGRATIONS_URL` set, all 210 Postgres/migration tests ran
   (including `TestMigrationsApply` up/down/up), and the only remaining skip
   was `TestS3LiveRoundTrip` in `internal/blobs` because `KERN_TEST_S3_ENDPOINT`
   was unset and no MinIO/S3 service is available here.

| Gate | Tests affected | When unset | Verified behavior |
| --- | --- | --- | --- |
| `KERN_TEST_DATABASE_URL` | 209 tests across `internal/api` (65), `internal/orchestrator` (29), `internal/store` (115) | Skip because they truncate and query real Postgres tables | All 209 ran and passed against scratch Postgres |
| `KERN_TEST_MIGRATIONS_URL` | `migrations.TestMigrationsApply` (1) | Skips full up/down/up migration cycle | Ran and passed (24.7s) against scratch Postgres |
| `KERN_TEST_S3_ENDPOINT` | `TestS3LiveRoundTrip` in `internal/blobs` (1) | Skips live MinIO/S3 round-trip | Skipped here (no S3/MinIO service); filesystem driver tests pass |

Capability-gated tests only skip when the host actually lacks the primitive
(`sh` on `PATH`, `git`, Linux `openat2`/symlink support, IPv6 loopback,
supported host/arch, filesystem usage, or GNU `timeout`). On this Linux
reference host none of them skipped; they ran and passed.

### Exact skip list from the default no-DB run (211 tests)

| Package | Skipped tests in the default no-DB run |
| --- | --- |
| `internal/api` | `TestDispatchActionableFailureEmitsSignedWebhookAndSSE`, `TestDispatchSuppressesTransientFailures`, `TestEventsStreamSSE`, `TestMCPExecReproSandboxAndPatchValidation`, `TestClaimJobWakesOnEnqueue`, `TestClaimJobIdleWaitQueries`, `TestConsoleAdminRouteMatrixByRole`, `TestForkPRApprovalRequiresAdminRole`, `TestSecretVisibilityAndLogRedaction`, `TestDeploymentHealthSchedulingPersistsSuccessAndSkipsFailure`, `TestGitHubDeploymentSyncLifecycle`, `TestGitHubDeploymentSyncDegradesOn403`, `TestPRClosedWebhookTearsDownPreviewEnvironment`, `TestDeploymentRollbackTargetsLastGreenAndRespectsProtection`, `TestDeploymentRollbackRespectsBranchPolicy`, `TestDeploymentRollbackNoGreen`, `TestDeploymentPromotionRespectsApprovalsAndAudits`, `TestDeploymentPromoteBranchPolicyAndValidation`, `TestExecRBAC`, `TestExecTTYCreateResizeAndTrustGate`, `TestAdvanceRunBeforeGitHubCheck`, `TestDistributedLoginLimiterAcrossReplicas`, `TestOrgRunQuotaAPI`, `TestOrgBlobQuotaAPI`, `TestGHCacheReserveUploadCommitCycle`, `TestGHCacheReserveExistingKeySucceeds`, `TestGHCacheCommitEvictsOverflow`, `TestGHCacheLookupAndReserveHealMissingBlob`, `TestGHCacheHAUploadsAcrossReplicas`, `TestContributorInviteEndToEnd`, `TestMCPResolveWorkflow`, `TestOIDCJobTokenMintAndVerify`, `TestOIDCJobTokenEnvironmentSubjectAndAudience`, `TestOIDCJobTokenRefusals`, `TestOIDCJobTokenRunnerTokenAuth`, `TestOIDCClaimTokenOnlyWhenEligible`, `TestOrgsListCreateAndSwitch`, `TestUploadSourceRejectsOverLimitAndDeletesBlob`, `TestOIDCSSOHappyPathPKCEAndSession`, `TestOIDCSSOStateAndNonceRejection`, `TestOIDCSSOJWKSKidRotation`, `TestOIDCSSOUnverifiedEmailRefusesLinkAndBreakGlassStays`, `TestOIDCSSORolePrecedenceAndSync`, `TestOIDCSSOJITOffAndMeta`, `TestOIDCSSODisabledRoutesMetaAndLocalLogin`, `TestOIDCSSOOrgBindingIsolation`, `TestTestResultRoutesAuthAndFlakes`, `TestProjectSettingsFlakyQuarantineValidation`, `TestWebhookPullRequestPathFilters`, `TestWebhookPullRequestPathLookupErrorSkips`, `TestWebhookMergeGroupChecksRequestedAndDestroyed`, `TestMetricsEndpointRendersValidPrometheusText`, `TestCachedOrgSettingsInvalidatesOnWrite`, `TestArtifactQuotaBytes`, `TestReleaseWebhookRecordsLedgerAndListIsolation`, `TestArtifactProvenanceEndpointAccuracyAndIsolation`, `TestTenantIsolationExhaustiveREST`, `TestTenantIsolationExhaustiveMCP`, `TestAutoConnectReposOffByDefault`, `TestAutoConnectCreatesIdempotentlyAndHandlesSlugCollision`, `TestAutoConnectRemovalAuditsWithoutDeletingHistory`, `TestAutoConnectOrgIsolation`, `TestInstallationWebhookSignatureAndDeliveryOrg`, `TestGetWebhookDeliveryRendersTrimmedPayload`, `TestWorkflowReadinessReleaseShape` |
| `internal/blobs` | `TestS3LiveRoundTrip` |
| `internal/orchestrator` | `TestAdvanceRunSkipsDependentsAfterFailure`, `TestAdvanceRunContinueOnErrorReleasesDependents`, `TestAdvanceRunContinueOnErrorDoesNotFailTheRun`, `TestAdvanceRunAlwaysAndFailureConditions`, `TestAdvanceRunMissingNeedAndBadIfSkip`, `TestAdvanceRunFailFastCancelsSiblings`, `TestAdvanceRunCancelledNeedCancelsTheRun`, `TestAdvanceRunIgnoresQueuedRuns`, `TestAdvanceRunEnvironmentGates`, `TestStartRunDisabledWorkflow`, `TestRelieveDiskPressureEvictsGlobalLRU`, `TestAdvanceRunDynamicMatrixExpandsMatrixJobs`, `TestAdvanceRunDynamicMatrixIfFalseSkipsPlaceholder`, `TestAdvanceRunDynamicMatrixAlwaysAfterFailedNeed`, `TestAdvanceRunDynamicMatrixInvalidFailsPlaceholder/invalid_json`, `TestAdvanceRunDynamicMatrixInvalidFailsPlaceholder/empty_array`, `TestAdvanceRunDynamicMatrixInvalidFailsPlaceholder/over_256_cap`, `TestExpandEachRunner`, `TestDispatchInputsResolveRunsOn`, `TestZeroLabelJobFailsSeed`, `TestDispatchInputsLeaveUnresolvedLiteral`, `TestAdvanceRunResolvesJobConcurrencyAtEnqueue`, `TestAdvanceRunDynamicMatrixChildrenCarryConcurrencyAndMaxParallel`, `TestTagPushSeedsSelfHostedReleaseJob`, `TestReusableCallerFailureAndCancelPropagate/failure`, `TestReusableCallerFailureAndCancelPropagate/cancelled`, `TestStartRunReusableCallerMatrixAndConcurrency`, `TestStartRunDispatchInputDefaultsAndRequired`, `TestTickPhasesNonBlockingStatusHooks` |
| `internal/store` | `TestActiveRunIDsOnlyAdvanceableRuns`, `TestArtifactQuotaConcurrent`, `TestArtifactQuotaOverwrite`, `TestClaimWarmAffinityTiebreak`, `TestClaimWarmAffinityNeverSuppressesWork/busy_warm_peer`, `TestClaimWarmAffinityNeverSuppressesWork/draining_warm_peer`, `TestClaimWarmAffinityNeverSuppressesWork/paused_warm_peer`, `TestClaimStarvationGuard`, `TestClaimYieldsToCoolerPeer`, `TestClaimCPUTieWithinMargin`, `TestClaimCPUUnknownTreatedAsBusy`, `TestClaimNotBlockedByPausedPeer`, `TestClaimNotBlockedByIneligibleHostPeer`, `TestClaimNotBlockedByNonDockerPeer`, `TestClaimStillYieldsOnJobCount`, `TestJobClassification`, `TestClaimRespectsProjectConcurrencyCap`, `TestClaimConcurrencyCapZeroIsUncapped`, `TestConcurrencyCappedJobs`, `TestDockerJobPrefersKernDockerRunner`, `TestDockerJobFallsBackWithoutCapableRunner`, `TestDockerJobForkRunUnaffected`, `TestPlainJobIgnoresKernDockerPreference`, `TestRunnerEgress24h`, `TestExecRequestLifecycle`, `TestHostExecutorTrustGate`, `TestHostExecutorPullRequestGate`, `TestHeartbeatPreservesMetricsWhenOmitted`, `TestScheduledWorkflowsLatestOnly`, `TestRunProjectsAndJobsForRunsInOrg`, `TestProjectSummariesAndRunnerActiveJobSummaries`, `TestHostRunnerCannotClaimUntrusted`, `TestClaimRace`, `TestLeaseReaping`, `TestCancelInProgress`, `TestCancelInProgressNoGroup`, `TestEnvironmentApprovalGate`, `TestDeploymentReject`, `TestEnvironmentRules`, `TestFleetSlots`, `TestRunApprovalHold`, `TestRunnerActiveJobs`, `TestCancelOrphanedJobs`, `TestProjectsByRepoFullNameCaseInsensitive`, `TestClaimJobEnforcesMaxParallel`, `TestClaimJobSerializesJobConcurrencyGroup`, `TestClaimJobJobConcurrencyCancelsInProgress`, `TestJobsReadyNotifications`, `TestUnmatchedQueuedJobs`, `TestUnmatchedQueuedJobsPaused`, `TestLeaderSessionLifecycle`, `TestClaimOOMRetryPrefersHigherFreeMemoryPeer`, `TestRequeueMemBoostClampsFactor`, `TestRequeueMemBoostSkipsUntrustedFork`, `TestMembersLifecycle`, `TestMultiOrgMembershipsAndSessionSwitch`, `TestRemoveMemberMultiOrgSessionRetention`, `TestOIDCFlowSingleUseAndExpiry`, `TestOIDCIdentityLinkJITAndLastOwnerGuard`, `TestOIDCIdentityOrgIsolation`, `TestLoginAttemptsBucketsResetAndPrune`, `TestOrgRunQuotaConcurrentAndIsolated`, `TestOrgBlobQuotaConcurrentAcrossProjects`, `TestOrgBlobQuotaOverwrite`, `TestTerminalJobEndsPreviews`, `TestRequeuedJobKeepsPreviewOffer`, `TestQueueReasonsPausedAndLabels`, `TestQueueReasonsDepthAndConcurrency`, `TestReleaseBoost`, `TestReleaseBoostWinsClaim`, `TestReleaseLedgerUpsertUpdateAndOrgScope`, `TestArtifactProvenanceAccuracyAndOrgScope`, `TestClaimRetryAntiAffinity`, `TestClaimRetryAntiAffinitySolo`, `TestClaimRetryAntiAffinityPingPong`, `TestClearedRunsHiddenFromLists`, `TestRunFiltersAndCounts`, `TestRunClassificationFilter`, `TestClearCancelledRunsScoped`, `TestPreviousGreenRunAndSimilarFailures`, `TestRunPrefix`, `TestRunnerRolloutOneAtATimePerPoolAndRelease`, `TestRunnerRolloutStartsOnClaimGatePausedRunner`, `TestRunnerRolloutDrainsActiveJobsBeforeSwap`, `TestRunnerRolloutTimeoutRollback`, `TestClaimJobMinRunnerVersionQuarantine`, `TestClaimJobQuarantineDevRunners`, `TestTimeoutOverdueJobs`, `TestCacheLookupAndEviction`, `TestCacheOverflowEviction`, `TestWebhookDeliveryIsIdempotent`, `TestClaimStaleGithubDeliveries`, `TestHeartbeatRefreshesVersionAndDisk`, `TestHeartbeatRefreshesLabels`, `TestMarkStaleRunnersOffline`, `TestStepMedians`, `TestClaimJobNeverCrossesOrgs`, `TestArtifactOrgScope`, `TestDeploymentApprovalOrgScope`, `TestRemediationOrgScope`, `TestWebhookDeliveryOrgScope`, `TestOverviewAndRunListsOrgScope`, `TestProjectFlakesSameSHAFlipAndOrgIsolation`, `TestTokenConcurrencyCap`, `TestTraceparentPersistedAndReturnedOnClaim`, `TestProjectVars`, `TestIgnoredWebhookPayloadTrimmedOnProcessed`, `TestPruneIgnoredWebhookDeliveries`, `TestPruneIgnoredWebhookDeliveriesBatches`, `TestWorkflowVersionDedupBodies`, `TestWorkflowVersionTrustIsolation`, `TestPruneWorkflowVersions`, `TestWorkflowVersionTrust`, `TestLatestWorkflowVersionTrustedOnly`, `TestScheduledWorkflowsTrustedOnly` |
| `migrations` | `TestMigrationsApply` |

## Last verified run

Run on the `feat/console-sovereignty-craft` branch on 2026-12-25 against a
local scratch PostgreSQL 16 container. The final DB-enabled run passed with
only `TestS3LiveRoundTrip` in `internal/blobs` skipped as recorded above. One
earlier full run hit the timing-sensitive `TestStartServicesParallelFailures`
under shared-host CPU contention; its targeted rerun passed (0.78s) and the
subsequent full runs passed. Real-time browser checks (1440 px and 390 px,
light and dark) and the 100k-line log measurement are recorded in the pull
request.
