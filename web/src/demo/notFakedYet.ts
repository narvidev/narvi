// The endpoints the demo does not answer, each with its reason. A call to
// one gets the server's error shape with status 501, which the screen
// renders as a failed request. __tests__/endpointCoverage.test.ts fails
// when an endpoints.ts function is neither answered by a route in
// ./server.ts nor listed here, when a listed one is in fact answered, and
// when a listed one does not get that 501.
//
// The list is empty: every endpoint a screen calls, and the few no screen
// calls yet, is answered. What the demo cannot do is outside the REST API
// altogether: the GitHub, Slack, Linear and provider pages a link or a
// device flow would open (every such link points at a reserved .example
// domain), and the SSO sign-in redirect, which `vite --mode demo` sends to
// the demo page itself. A new endpoints.ts function lands here, with its
// reason, until it is faked.
import type { EndpointName } from './server'

export const NOT_FAKED_YET: Partial<Record<EndpointName, string>> = {}
