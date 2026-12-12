package vr

// Every query the collector sends is one of these constants. A value that a
// user, an endpoint or the ledger can influence is never put into the text. It
// travels as a VQL environment parameter (--env Name=Value) and the text refers
// to it by name. Strings from the environment are converted with int(int=...)
// and parse_json(...), where a number or a structure is needed.
//
// Environment names used below:
//
//	ClientId, FlowId  identifiers, checked against a pattern before use
//	Artifacts         JSON array of artifact names (from a shipped profile)
//	Spec              JSON object of artifact parameters (from a shipped profile)
//	Timeout, CpuLimit, MaxBytes   numbers as text
//	VfsPath           the server's own path of one upload, as the server listed it
//	Offset, ChunkSize numbers as text
//	ArtifactName      the name of one result source
//	VfsPaths          JSON array of the server paths of a batch of small uploads
const (
	qPing = `SELECT 1 AS ok FROM scope()`

	qClients = `SELECT client_id, os_info.fqdn AS fqdn, os_info.system AS os, last_seen_at FROM clients()`

	qArtifactNames = `SELECT name FROM artifact_definitions()`

	qCollect = `SELECT collect_client(client_id=ClientId, artifacts=parse_json_array(data=Artifacts), ` +
		`spec=parse_json(data=Spec), timeout=int(int=Timeout), cpu_limit=int(int=CpuLimit), ` +
		`max_bytes=int(int=MaxBytes)).flow_id AS FlowId FROM scope()`

	qFlow = `SELECT session_id, state, status, start_time, total_uploaded_files, total_uploaded_bytes, ` +
		`total_collected_rows, artifacts_with_results, request.max_upload_bytes AS max_upload_bytes ` +
		`FROM flows(client_id=ClientId, flow_id=FlowId)`

	qCancel = `SELECT cancel_flow(client_id=ClientId, flow_id=FlowId) AS Cancelled FROM scope()`

	qUploads = `SELECT str(str=vfs_path) AS VfsPath, Upload.Path AS Path, Upload.StoredSize AS StoredSize, ` +
		`hash(path=vfs_path, accessor="fs", hashselect=["SHA256"], max_size=int(int=MaxBytes)).SHA256 AS SHA256 ` +
		`FROM uploads(client_id=ClientId, flow_id=FlowId)`

	// qChunk reads one bounded piece of one upload. Joining through uploads()
	// keeps the read inside this flow, whatever VfsPath says.
	qChunk = `SELECT base64encode(string=read_file(filename=vfs_path, accessor="fs", ` +
		`offset=int(int=Offset), length=int(int=ChunkSize))) AS Chunk ` +
		`FROM uploads(client_id=ClientId, flow_id=FlowId) WHERE str(str=vfs_path) = VfsPath`

	qResults = `SELECT * FROM flow_results(client_id=ClientId, flow_id=FlowId, artifact=ArtifactName)`

	// qBatch reads many small uploads in one call. The list of paths is one JSON
	// array in the environment; only files of this flow can match.
	qBatch = `SELECT str(str=vfs_path) AS VfsPath, base64encode(string=read_file(filename=vfs_path, accessor="fs", ` +
		`offset=0, length=int(int=ChunkSize))) AS Chunk ` +
		`FROM uploads(client_id=ClientId, flow_id=FlowId) WHERE str(str=vfs_path) IN parse_json_array(data=VfsPaths)`

	// qFlowList lists the newest flows of a client with who made them.
	qFlowList = `SELECT session_id, create_time, request.creator AS creator, request.artifacts AS artifacts ` +
		`FROM flows(client_id=ClientId) ORDER BY create_time DESC LIMIT 200`
)

// allQueries lists every constant. A test checks that nothing else is sent.
var allQueries = []string{qPing, qClients, qArtifactNames, qCollect, qFlow, qCancel, qUploads, qChunk, qResults, qBatch, qFlowList}
