package tools

// removed holds the tools of older versions. Google keeps its list of tools until
// the owner presses "Sync", so Gemini can still call them. The answer is one
// sentence with the new way, for a call and for a script.
var removed = map[string]string{
	"list_skills":      "list_skills was removed: call workspace_context, which has the list of skills.",
	"server_info":      "server_info was removed: call workspace_context, which has the workspace, the sandbox, and the level.",
	"poll_execution":   "poll_execution was removed: call manage_task with Action \"status\" and the execution_id as TaskId.",
	"cancel_execution": "cancel_execution was removed: call manage_task with Action \"kill\" and the execution_id as TaskId.",
	"session_memory":   "session_memory was removed: call manage_plan with a Note for the next chat, and use mem.set and mem.get inside a script.",
}
