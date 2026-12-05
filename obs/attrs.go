package obs

// Attribute names shared by logs, spans and metrics across every Waft
// module. Use these constants instead of string literals so that a log
// line, a span and a metric about the same thing can be correlated.
//
// Names in the waft.* namespace follow the OpenTelemetry naming rules:
// lower case, dot separated, with the most general part first. Values must
// never contain secrets.
const (
	// AttrRunID identifies one execution of a workflow or query. Every log
	// line and span of the run carries it.
	AttrRunID = "waft.run.id"
	// AttrNodeID identifies a node inside a workflow run.
	AttrNodeID = "waft.node.id"
	// AttrConnectorUID is the unique identifier of a connector.
	AttrConnectorUID = "waft.connector.uid"
	// AttrConnectorVersion is the version of a connector manifest.
	AttrConnectorVersion = "waft.connector.version"
	// AttrOperation is the name of a connector operation or action, for
	// example "listIssues".
	AttrOperation = "waft.operation"
	// AttrTenant identifies the tenant a request runs for.
	AttrTenant = "waft.tenant"
	// AttrCaller identifies who started the request: a user, a service
	// account or a client. It must be an identifier, never a credential.
	AttrCaller = "waft.caller"
	// AttrWorkflowUID is the unique identifier of a workflow definition.
	AttrWorkflowUID = "waft.workflow.uid"
	// AttrWorkflowVersion is the version of a workflow definition.
	AttrWorkflowVersion = "waft.workflow.version"
	// AttrFrameStatus is the result status of a frame, for example
	// "complete" or "partial".
	AttrFrameStatus = "waft.frame.status"
	// AttrFrameRows is the number of rows in a frame.
	AttrFrameRows = "waft.frame.rows"
	// AttrErrorCode is the stable, machine-readable code of an error, for
	// example "connector.rate_limited".
	AttrErrorCode = "waft.error.code"
	// AttrErrorCategory is the category of an error, for example
	// "retryable" or "auth".
	AttrErrorCategory = "waft.error.category"
	// AttrDependency names an outside dependency (an upstream API, a
	// database, a secret store) in the dependency metrics.
	AttrDependency = "waft.dependency.name"

	// AttrTraceID is the log attribute holding the hex trace id of the
	// active span. It uses the OpenTelemetry log data model name, not the
	// waft.* namespace, so log backends can link logs to traces.
	AttrTraceID = "trace_id"
	// AttrSpanID is the log attribute holding the hex span id of the
	// active span.
	AttrSpanID = "span_id"
)

// Metric names produced by [DependencyMetrics].
const (
	// MetricDependencyRequests counts calls to a dependency.
	MetricDependencyRequests = "waft.dependency.requests"
	// MetricDependencyErrors counts failed calls to a dependency.
	MetricDependencyErrors = "waft.dependency.errors"
	// MetricDependencyDuration is a histogram of call durations in seconds.
	MetricDependencyDuration = "waft.dependency.duration"
)
