package server

import "net/http"

// Who may call what: one table, keyed by each route's registered pattern.
//
// For every route it says how far each kind of caller gets:
//
//   - agent: an agent-role caller (this host's agents with the agent token,
//     and a peer's agents, which the peer forwards);
//   - tagged: a tagged worker (a node WhoIs identified by its tag and the
//     hub's capability: see capauth.go);
//   - chat: a "Chat about this" helper (chatrole.go);
//
// and whether an agent's request is answered here rather than sent on to the
// hub (local), whether the route has no guard at all and the handler decides
// (open), and whether a write as the user also passes userGate (gate). The
// user is let in on every route but from an agent's pane (originGate).
//
// guard reads this table and nothing else: a route that is not in it is the
// user's alone. TestEveryRouteHasAPolicy fails on a registered route that is
// missing here, so a new route says who may reach it when it is added.
//
// The guard refuses a caller whose reach is reachNone. Every other value lets
// the caller through to the handler and names the rule the handler applies to
// it; TestRouteMatrix records the answers.

// reach is how far one kind of caller gets on a route.
type reach uint8

const (
	// reachNone: the guard refuses it.
	reachNone reach = iota
	// reachAny: let in, with no rule of the handler's own for this caller
	// beyond the read scopes (scope.go) and the sides (labels.go).
	reachAny
	// reachCoordinator: the handler admits a recorded coordinator only
	// (ownerOrCoord with no owner).
	reachCoordinator
	// reachOwnerOrCoord: the handler admits the owner of what the request
	// names (a plan's owner, a handoff's requester, a set's filer), or a
	// coordinator (ownerOrCoord).
	reachOwnerOrCoord
	// reachSelfOrCoord: the handler admits the calling agent about itself,
	// or a coordinator.
	reachSelfOrCoord
	// reachOwnHostOrCoord: an agent reaches its own host's agents; a
	// coordinator any host's (readGuard).
	reachOwnHostOrCoord
	// reachOwnHost: a tagged worker reaches only its own host's entries
	// (caller.mayTouch, and the views in taggedscope.go).
	reachOwnHost
	// reachOwnHostOrCoordTarget: a tagged worker reaches its own host's
	// agents and the coordinators (promptGuard).
	reachOwnHostOrCoordTarget
	// reachOwnPage: a chat helper reaches only its own Page (the {id} in the
	// path).
	reachOwnPage
	// reachRefused: let in, and the handler refuses this caller with an
	// answer of its own.
	reachRefused
)

// gateKind is a check on the user's own requests beyond originGate.
type gateKind uint8

const (
	gateNone gateKind = iota
	// gateUser: the write is the user's alone, and also refused when it is
	// relayed from a host labelled work (userGate, logingate.go).
	gateUser
)

// policy is one route's entry in the table.
type policy struct {
	agent, tagged, chat reach
	// local: an agent's request is answered on this host, never sent on to
	// the hub.
	local bool
	// open: no guard in front of the handler; it decides who it answers (the
	// app's files, the page library, a permit that checks its caller
	// itself). A handler that calls guard itself gets the rest of the entry.
	open bool
	gate gateKind
	// why says how the handler keeps a tagged worker to its own host's work
	// (for the routes a tagged worker reaches).
	why string
	// fields are the body fields that name work beyond the caller's host,
	// each checked by nameRefusal (bodyfields.go).
	fields []bodyField
}

// policyOf is the route's entry; a route with none is the user's alone.
func policyOf(pattern string) policy { return policies[pattern] }

// policyOfRequest is the entry of the route that matched r.
func policyOfRequest(r *http.Request) policy { return policyOf(r.Pattern) }

// access is the guard the entry asks for, in the words the route list uses
// (routetable.go).
func (p policy) access() access {
	switch {
	case p.open:
		return selfChecked
	case p.agent == reachNone:
		return userOnly
	case p.local:
		return agentLocal
	case p.tagged == reachNone:
		return agentOK
	}
	return workerOK
}

var policies = map[string]policy{
	"GET /":                                                            {open: true},
	"GET /api/recall/status":                                           {},
	"GET /api/recall/facets":                                           {},
	"GET /api/recall/search":                                           {},
	"GET /api/recall/recent":                                           {},
	"GET /api/recall/sessions/{host}/{kind}/{id}":                      {},
	"GET /api/recall/threads/{id}":                                     {},
	"GET /api/recall/sessions":                                         {},
	"GET /api/recall/produced":                                         {},
	"GET /api/recall/sessions/{host}/{kind}/{id}/produced":             {},
	"GET /api/recall/sessions/{host}/{kind}/{id}/hits":                 {},
	"POST /api/recall/query":                                           {agent: reachAny},
	"GET /api/usage":                                                   {agent: reachCoordinator},
	"GET /api/usage/sessions":                                          {},
	"GET /api/usage/limits":                                            {},
	"GET /api/usage/prices":                                            {},
	"GET /api/summaries":                                               {}, // the user's alone: every agent role is refused, coordinators too
	"GET /api/summaries/preview":                                       {}, // what would be sent for an agent: the user's alone too
	"PUT /api/usage/prices":                                            {},
	"GET /api/version":                                                 {agent: reachAny, tagged: reachAny, local: true, why: "no host data"},
	"GET /api/test-mode":                                               {},
	"POST /api/test/seed":                                              {},
	"POST /api/test/tell":                                              {},
	"POST /api/test/todo":                                              {},
	"GET /api/stt":                                                     {},
	"GET /stt/{version}/{path...}":                                     {open: true},
	"GET /api/whoami":                                                  {agent: reachAny, tagged: reachAny, chat: reachAny, local: true, why: "the caller itself"},
	"GET /api/playbook":                                                {agent: reachAny, tagged: reachAny, local: true, why: "static text"},
	"GET /api/agents":                                                  {agent: reachAny, tagged: reachOwnHost, why: "the slim view"},
	"GET /api/agents/{target}/output":                                  {agent: reachOwnHostOrCoord},
	"GET /api/agents/{target}/transcript":                              {agent: reachOwnHostOrCoord},
	"GET /api/agents/{target}/subagents/{sub}/transcript":              {agent: reachOwnHostOrCoord},
	"POST /api/agents/{target}/prompt":                                 {agent: reachAny, tagged: reachOwnHostOrCoordTarget, why: "promptGuard: its own host's agents or a coordinator"},
	"POST /api/agents/{target}/model":                                  {agent: reachAny},
	"POST /api/hosts/{host}/agents/{target}/model":                     {agent: reachAny},
	"GET /api/agents/{target}/context":                                 {},
	"POST /api/agents/{target}/reset":                                  {},
	"POST /api/agents/{target}/noticeseen":                             {},
	"POST /api/agents/{target}/keys":                                   {},
	"POST /api/agents/{target}/seen":                                   {},
	"POST /api/hosts/{host}/agents/{target}/seen":                      {},
	"GET /api/agents/{target}/dialog":                                  {},
	"GET /api/agents/{target}/activity":                                {},
	"POST /api/agents/{target}/answer":                                 {},
	"POST /api/agents/{target}/image":                                  {},
	"GET /api/hosts":                                                   {agent: reachAny, tagged: reachAny, why: "host names and health"},
	"GET /api/peers":                                                   {},
	"POST /api/peers":                                                  {},
	"DELETE /api/peers/{name}":                                         {},
	"PUT /api/peers/{name}/instance":                                   {},
	"POST /api/peers/announce":                                         {agent: reachRefused, tagged: reachOwnHost, local: true, why: "a tagged node registers itself only"},
	"GET /api/hosts/{host}/agents/{target}/output":                     {agent: reachOwnHostOrCoord},
	"GET /api/hosts/{host}/agents/{target}/transcript":                 {agent: reachOwnHostOrCoord},
	"GET /api/hosts/{host}/agents/{target}/subagents/{sub}/transcript": {agent: reachOwnHostOrCoord},
	"POST /api/hosts/{host}/agents/{target}/prompt":                    {agent: reachAny, tagged: reachOwnHostOrCoordTarget, why: "promptGuard: its own host's agents or a coordinator"},
	"POST /api/hosts/{host}/agents/{target}/keys":                      {},
	"GET /api/hosts/{host}/agents/{target}/dialog":                     {},
	"GET /api/hosts/{host}/agents/{target}/activity":                   {},
	"POST /api/hosts/{host}/agents/{target}/answer":                    {},
	"POST /api/hosts/{host}/agents/{target}/image":                     {},
	"GET /api/launch/options":                                          {},
	"GET /api/launch/dirs":                                             {},
	"GET /api/models":                                                  {agent: reachAny},
	"GET /api/settings":                                                {agent: reachAny, tagged: reachOwnHost, why: "settingsGuard: its own host's"},
	"PUT /api/settings":                                                {gate: gateUser},
	"GET /api/hosts/{host}/settings":                                   {agent: reachAny, tagged: reachOwnHost, why: "settingsGuard: its own host's"},
	"PUT /api/hosts/{host}/settings":                                   {gate: gateUser},
	"GET /api/hosts/{host}/models":                                     {agent: reachAny},
	"POST /api/launch":                                                 {},
	"GET /api/hosts/{host}/launch/options":                             {},
	"GET /api/hosts/{host}/launch/dirs":                                {},
	"POST /api/hosts/{host}/launch":                                    {},
	"GET /api/agents/{target}/diff":                                    {agent: reachAny},
	"GET /api/agents/{target}/file":                                    {agent: reachAny},
	"GET /api/hosts/{host}/agents/{target}/diff":                       {agent: reachAny},
	"GET /api/hosts/{host}/agents/{target}/file":                       {agent: reachAny},
	"GET /api/agents/{target}/panel/events":                            {agent: reachAny},
	"GET /api/hosts/{host}/agents/{target}/panel/events":               {agent: reachAny},
	"POST /api/show":                                                   {agent: reachSelfOrCoord},
	"GET /api/panel/diff":                                              {},
	"GET /api/panel/file":                                              {},
	"GET /api/repos":                                                   {},
	"GET /api/checks":                                                  {},
	"GET /api/probe":                                                   {},
	"POST /api/worker":                                                 {},
	"POST /api/remove":                                                 {},
	"POST /api/stale-branch":                                           {},
	"POST /api/push":                                                   {agent: reachAny},
	"POST /api/push/preview":                                           {},
	"POST /api/push/run":                                               {},
	"POST /api/scratch":                                                {agent: reachAny, tagged: reachRefused, local: true},
	"POST /api/park":                                                   {},
	"POST /api/build-sweep":                                            {},
	"POST /api/buildout/clear":                                         {},
	"POST /api/hosts/{host}/build-sweep":                               {},
	"POST /api/resume":                                                 {},
	"GET /api/parked":                                                  {agent: reachAny},
	"POST /api/hosts/{host}/park":                                      {},
	"POST /api/hosts/{host}/resume":                                    {},
	"POST /api/signin":                                                 {},
	"GET /api/signin/{id}":                                             {},
	"POST /api/signin/{id}/code":                                       {},
	"DELETE /api/signin/{id}":                                          {},
	"POST /api/hosts/{host}/signin":                                    {},
	"GET /api/hosts/{host}/signin/{id}":                                {},
	"POST /api/hosts/{host}/signin/{id}/code":                          {},
	"DELETE /api/hosts/{host}/signin/{id}":                             {},
	"POST /api/restart":                                                {},
	"POST /api/hosts/{host}/restart":                                   {},
	"POST /api/restart/bulk":                                           {},
	"POST /api/hosts/{host}/restart/bulk":                              {},
	"POST /api/park/mark":                                              {},
	"POST /api/park/pin":                                               {},
	"POST /api/hosts/{host}/park/pin":                                  {},
	"GET /api/parked/all":                                              {agent: reachAny},
	"GET /api/hosts/{host}/parked":                                     {agent: reachAny},
	"GET /api/hosts/{host}/repos":                                      {},
	"GET /api/hosts/{host}/checks":                                     {},
	"GET /api/test-runs/{id}/log":                                      {},
	"GET /api/hosts/{host}/test-runs/{id}/log":                         {},
	"GET /api/ledger":                                                  {agent: reachAny, tagged: reachOwnHost, why: "taggedEntries: its own host's in full, other hosts in outline"},
	"GET /api/archived":                                                {agent: reachAny, tagged: reachOwnHost, why: "its own host's rows"},
	"POST /api/archived":                                               {agent: reachCoordinator},
	"POST /api/archived/restore":                                       {agent: reachCoordinator},
	"GET /api/inspect":                                                 {agent: reachAny, tagged: reachOwnHost, why: "its own host's agents"},
	"GET /api/ledger/{id}/hubcheck":                                    {agent: reachAny, tagged: reachOwnHost, why: "its own host's entries"},
	"POST /api/handoffs":                                               {agent: reachAny},
	"POST /api/handoffs/{id}/release":                                  {agent: reachOwnerOrCoord},
	"POST /api/handoffs/{id}/cancel":                                   {agent: reachOwnerOrCoord},
	"POST /api/handoffs/{id}/hold":                                     {agent: reachOwnerOrCoord},
	"POST /api/handoffs/{id}/loop":                                     {agent: reachOwnerOrCoord},
	"POST /api/handoffs/{id}/standing":                                 {agent: reachOwnerOrCoord},
	"POST /api/report":                                                 {agent: reachAny, tagged: reachOwnHost, why: "its own entry"},
	"POST /api/landings":                                               {agent: reachOwnerOrCoord},
	"POST /api/landings/ready":                                         {agent: reachAny},
	"POST /api/upgrade/permit":                                         {agent: reachRefused, tagged: reachRefused, local: true, open: true},
	"POST /api/gpg/permit":                                             {agent: reachRefused, tagged: reachRefused, local: true},
	"GET /api/landings/queue":                                          {agent: reachAny},
	"POST /api/landings/queue":                                         {agent: reachCoordinator},
	"POST /api/plans":                                                  {agent: reachAny},
	"GET /api/hub/versions":                                            {agent: reachAny},
	"GET /api/plans":                                                   {agent: reachAny},
	"GET /api/plans/{id}":                                              {agent: reachAny},
	"POST /api/plans/{id}/size":                                        {agent: reachOwnerOrCoord},
	"POST /api/plans/{id}/slices":                                      {agent: reachOwnerOrCoord},
	"POST /api/plans/{id}/sendback":                                    {agent: reachOwnerOrCoord},
	"POST /api/plans/{id}/issue":                                       {agent: reachOwnerOrCoord},
	"POST /api/plans/{id}/cancel":                                      {agent: reachOwnerOrCoord},
	"POST /api/plans/{id}/replaced":                                    {agent: reachOwnerOrCoord},
	"POST /api/queue":                                                  {agent: reachAny, tagged: reachOwnHostOrCoordTarget, why: "promptGuard's rule: its own host's agents or a coordinator"},
	"GET /api/queue":                                                   {agent: reachAny, tagged: reachOwnHost, why: "taggedQueue: prompts to or from its own host"},
	"DELETE /api/queue/{id}":                                           {agent: reachAny, tagged: reachOwnHost, why: "what its own host queued"},
	"POST /api/queue/{id}/release":                                     {gate: gateUser},
	"POST /api/todos":                                                  {agent: reachAny, tagged: reachOwnHost, why: "no plan; Pages it sees; waits on itself or a coordinator", fields: []bodyField{fieldPlan, fieldPage, fieldWaiting}},
	"POST /api/approvals":                                              {agent: reachAny, tagged: reachOwnHost, why: "its own host only"},
	"GET /api/passkeys":                                                {agent: reachAny, tagged: reachAny, why: "names, no secrets"},
	"POST /api/approvals/{id}/withdraw":                                {agent: reachAny, tagged: reachOwnHost, why: "what it asked for"},
	"GET /api/approvals/{id}":                                          {},
	"POST /api/approvals/{id}/respond":                                 {},
	"POST /api/gpg/complete":                                           {},
	"POST /api/passkeys/register/begin":                                {},
	"POST /api/passkeys/register/finish":                               {},
	"PUT /api/passkeys/{id}":                                           {},
	"DELETE /api/passkeys/{id}":                                        {},
	"POST /api/todos/from-last":                                        {agent: reachAny, tagged: reachOwnHost, why: "its own last message only"},
	"GET /api/todos":                                                   {agent: reachAny, tagged: reachOwnHost, why: "todoVisible: its own host's items"},
	"GET /api/todos/{id}":                                              {agent: reachAny, tagged: reachOwnHost, why: "todoVisible: its own host's items"},
	"POST /api/todos/{id}/answer":                                      {agent: reachCoordinator},
	"PUT /api/todos/{id}/draft":                                        {agent: reachCoordinator},
	"POST /api/todos/{id}/decisions":                                   {agent: reachOwnerOrCoord},
	"POST /api/todos/{id}/submit":                                      {agent: reachCoordinator},
	"POST /api/todos/{id}/verdict":                                     {agent: reachCoordinator},
	"POST /api/todos/{id}/undo":                                        {agent: reachCoordinator},
	"POST /api/todos/{id}/done":                                        {agent: reachCoordinator},
	"POST /api/todos/{id}/drop":                                        {agent: reachCoordinator},
	"POST /api/todos/{id}/keep":                                        {agent: reachCoordinator},
	"POST /api/todos/{id}/dismiss":                                     {agent: reachCoordinator},
	"GET /api/release/upgrade":                                         {},
	"POST /api/release/upgrade":                                        {},
	"POST /api/release/check":                                          {},
	"POST /api/release/tag":                                            {},
	"GET /api/release/build":                                           {},
	"POST /api/release/deploy":                                         {},
	"GET /api/release/deploy":                                          {},
	"GET /api/releases":                                                {},
	"GET /api/board":                                                   {agent: reachAny},
	"GET /api/log":                                                     {agent: reachAny},
	"GET /api/shadow":                                                  {},
	"GET /api/release/{id}":                                            {},
	"POST /api/release/{id}/approve":                                   {},
	"POST /api/release/{id}/dismiss":                                   {},
	"POST /api/release/{id}/deploy":                                    {},
	"POST /api/hosts/{host}/release/upgrade":                           {},
	"POST /api/release/rollout":                                        {},
	"POST /api/release/rollout/pause":                                  {},
	"POST /api/release/rollout/resume":                                 {},
	"POST /api/release/rollout/cancel":                                 {},
	"POST /api/release/rollout/skip-soak":                              {},
	"GET /api/provisioner/preflight":                                   {},
	"GET /api/provisioner/catalog":                                     {},
	"GET /api/provision/nodes":                                         {},
	"GET /api/provision/catalog":                                       {},
	"POST /api/provision/refresh":                                      {},
	"POST /api/provisioner/plan":                                       {},
	"POST /api/provisioner/jobs":                                       {},
	"GET /api/provisioner/job":                                         {},
	"POST /api/provisioner/job/retry":                                  {},
	"POST /api/provisioner/job/cleanup":                                {},
	"POST /api/provision/plan":                                         {},
	"POST /api/provision":                                              {},
	"GET /api/provision/jobs/{id}":                                     {},
	"POST /api/provision/jobs/{id}/retry":                              {},
	"POST /api/provision/jobs/{id}/cleanup":                            {},
	"POST /api/provision/jobs/{id}/change":                             {},
	"GET /api/provisioner/hosts":                                       {},
	"POST /api/provisioner/host/destroy":                               {},
	"POST /api/provisioner/host/hold":                                  {},
	"POST /api/provisioner/host/fetch":                                 {},
	"POST /api/provisioner/host/start":                                 {},
	"POST /api/provisioner/host/stop":                                  {},
	"POST /api/provision/hosts/{name}/start":                           {agent: reachCoordinator},
	"POST /api/provision/hosts/{name}/stop":                            {agent: reachCoordinator},
	"GET /api/provision/wake":                                          {},
	"GET /api/provision/hosts":                                         {},
	"POST /api/provision/hosts/{name}/destroy":                         {},
	"POST /api/pages":                                                  {agent: reachAny, tagged: reachOwnHost, why: "its own Pages; no plan; its own host's handoffs", fields: []bodyField{fieldPlan, fieldHandoff}},
	"GET /api/pages":                                                   {agent: reachAny, tagged: reachOwnHost, why: "pageWho.sees: its own host's"},
	"GET /api/pages/{id}":                                              {agent: reachAny, tagged: reachOwnHost, chat: reachOwnPage, why: "pageWho.sees: its own host's"},
	"GET /api/pages/{id}/preview":                                      {agent: reachAny, tagged: reachOwnHost, why: "pageWho.sees: its own host's"},
	"PUT /api/pages/{id}/thumbs":                                       {agent: reachAny, tagged: reachOwnHost, why: "pageWho.mayChange: its own host's"},
	"GET /api/pages/{id}/thumb":                                        {agent: reachAny, tagged: reachOwnHost, why: "pageWho.sees: its own host's"},
	"DELETE /api/pages/{id}":                                           {agent: reachAny, tagged: reachOwnHost, why: "pageWho.mayChange: its own host's"},
	"POST /api/pages/{id}/chat":                                        {},
	"GET /api/pages/{id}/chat-options":                                 {},
	"POST /api/pages/{id}/note":                                        {agent: reachAny, tagged: reachOwnHost, chat: reachOwnPage, why: "pageWho.sees: its own host's"},
	"POST /api/pages/{id}/edit":                                        {agent: reachAny, tagged: reachOwnHost, chat: reachOwnPage, why: "pageWho.mayChange: its own host's"},
	"POST /api/pages/{id}/images":                                      {agent: reachAny, tagged: reachOwnHost, chat: reachOwnPage, why: "pageWho.mayChange: its own host's"},
	"POST /api/pages/{id}/grant":                                       {},
	"POST /api/pages/{id}/restore":                                     {},
	"POST /api/pages/{id}/comments":                                    {},
	"GET /api/pages/{id}/comments":                                     {},
	"DELETE /api/pages/{id}/comments/{cid}":                            {},
	"GET /p/_/{name}":                                                  {open: true},
	"GET /p/{id}":                                                      {},
	"GET /p/{id}/{ver}":                                                {},
	"GET /p/":                                                          {open: true},
	"POST /api/marks/reask":                                            {agent: reachAny},
	"POST /api/marks/cleanup":                                          {agent: reachAny},
	"POST /api/marks":                                                  {agent: reachAny},
	"POST /api/marks/clear":                                            {agent: reachAny},
	"POST /api/deliveries":                                             {agent: reachSelfOrCoord},
	"POST /api/sweep":                                                  {agent: reachAny},
	"GET /api/removals":                                                {},
	"POST /api/removals/confirm":                                       {},
	"POST /api/removals/undo":                                          {},
	"GET /api/coordinator":                                             {agent: reachAny},
	"POST /api/coordinator/reset":                                      {},
	"GET /api/roles":                                                   {agent: reachAny, tagged: reachAny, why: "to find its coordinator"},
	"GET /api/coordinators":                                            {agent: reachAny},
	"POST /api/roles":                                                  {gate: gateUser},
	"POST /api/roles/scope":                                            {gate: gateUser},
	"GET /api/labels":                                                  {agent: reachAny},
	"PUT /api/labels":                                                  {gate: gateUser},
	"PUT /api/labels/rule":                                             {gate: gateUser},
	"DELETE /api/labels":                                               {gate: gateUser},
	"POST /api/labels/propose":                                         {agent: reachAny},
	"POST /api/labels/confirm":                                         {gate: gateUser},
	"GET /api/labels/scopes":                                           {agent: reachAny},
	"GET /api/events":                                                  {},
	"GET /api/push/key":                                                {},
	"POST /api/push/subscribe":                                         {},
	"POST /api/push/unsubscribe":                                       {},
	"POST /api/push/test":                                              {},
	"POST /api/push/presence":                                          {},
}
