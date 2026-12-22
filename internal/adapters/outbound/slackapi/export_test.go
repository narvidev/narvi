// export_test.go bridges one unexported piece of Client to this package's
// external (slackapi_test) tests -- the standard Go "export_test.go"
// pattern.

package slackapi

// WaitForTeamLookup returns once no auth.test lookup is in flight on c. It
// joins the running one, if any, under the lookup's own singleflight key;
// with none running it returns at once and asks Slack nothing. A lookup is
// registered under that key before GetUserEmail or WarmInstallationTeam
// returns, so a test that has made its last call misses none.
func (c *Client) WaitForTeamLookup() {
	_, _, _ = c.teamLookups.Do(teamLookupKey, func() (any, error) { return "", nil })
}
