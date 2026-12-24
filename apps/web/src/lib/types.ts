// API types re-exported from the generated OpenAPI contract
// (apps/web/src/lib/api.gen.ts). Regenerate that file from openapi.yaml.
import type { components } from "./api.gen";

type Schemas = components["schemas"];

export type User = Schemas["User"];
export type Project = Schemas["Project"];
export type ProjectSummary = Schemas["ProjectSummary"];
export type Workflow = Schemas["Workflow"];
export type Diagnostic = Schemas["Diagnostic"];
export type RunStatus = Schemas["Run"]["status"];
export type Conclusion = Schemas["Run"]["conclusion"];
export type Run = Schemas["Run"];
export type Step = Schemas["Step"];
export type Annotation = Schemas["Annotation"];
export type StepSpec = Schemas["StepSpec"];
export type Job = Schemas["Job"];
export type Approval = Schemas["Approval"];
export type Environment = Schemas["Environment"];
export type Deployment = Schemas["Deployment"];
export type Preview = Schemas["Preview"];
export type RunDetail = Schemas["RunDetail"];
export type ActiveJobSummary = Schemas["ActiveJobSummary"];
export type Runner = Schemas["Runner"];
export type FleetMapPin = Schemas["FleetMapPin"];
export type FleetMapResponse = Schemas["FleetMapResponse"];
export type Overview = Schemas["Overview"];
export type OverviewResponse = Schemas["OverviewResponse"];
export type SecretSummary = Schemas["SecretSummary"];
export type ProjectVar = Schemas["ProjectVar"];
export type Artifact = Schemas["Artifact"];
export type CacheEntry = Schemas["CacheEntry"];
export type APIToken = Schemas["APIToken"];
export type WebhookDelivery = Schemas["WebhookDelivery"];
export type UsageReport = Schemas["UsageReport"];
export type UsageResponse = Schemas["UsageResponse"];
export type Notification = Schemas["Notification"];
export type AuditEvent = Schemas["AuditEvent"];
export type UpdateInfo = Schemas["UpdateInfo"];
export type Member = Schemas["Member"];
export type QueuedJob = Schemas["QueuedJob"];
export type DayCount = Schemas["DayCount"];
export type PublicRun = Schemas["PublicRun"];
export type PublicStep = Schemas["PublicStep"];
export type PublicJob = Schemas["PublicJob"];
export type PublicRunResponse = Schemas["PublicRunResponse"];
export type ProjectSettingsWrite = Schemas["ProjectSettingsWrite"];
