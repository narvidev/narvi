package review

// VerdictReminderMarker opens every verdict reminder's prompt
// (RenderVerdictReminderPrompt), so a reader of a stored prompt can tell a
// reminder from the review it follows.
const VerdictReminderMarker = "You completed a review of this pull request earlier in this session, but its verdict was never posted."

// RenderVerdictReminderPrompt is the prompt of the one follow-up turn that
// reminds a whole review attempt which completed without posting its
// verdict (technical plan §36.2): post the verdict of the review just
// completed, alone -- no second review, no sub-task, no question to the
// author, since nobody reads the session -- and, when that review is no
// longer held (the session's conversation did not survive), end without
// posting, which the backstop then records honestly. deep is the reminded
// turn's own depth, so the JSON body asked for is the one the verdict
// endpoint validates against that turn (verdictToolBlock): the endpoint
// attributes the follow-up's verdict to the reminded turn, its depth
// included.
func RenderVerdictReminderPrompt(deep bool) string {
	return VerdictReminderMarker + " Post that verdict now, through the verdict-posting tool below, from the review you already completed. " +
		"Do not review the pull request again, do not start any sub-task, and do not ask the author or anyone else anything: nobody reads this session, so a question here goes unanswered. " +
		"Report the sub-task results your completed review recorded, exactly as they happened. " +
		"If you no longer hold that review -- this session's earlier conversation is not available to you -- end your turn without posting anything.\n\n" +
		verdictToolBlock(deep)
}
