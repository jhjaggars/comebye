package server

// provisionRouteTable is the peer's and the hub's routes. Every one is the
// user role only (userOnly), but for starting and stopping a worker, which a
// coordinator may do too: TestProvisionRoutesAreUserOnly keeps it so.
func (s *Server) provisionRouteTable() []route {
	return []route{
		{"GET /api/provisioner/preflight", userOnly, s.ph.handlePeerPreflight},
		{"GET /api/provisioner/catalog", userOnly, s.ph.handlePeerCatalog},
		{"GET /api/provision/nodes", userOnly, s.ph.handleProvisionNodes},
		{"GET /api/provision/catalog", userOnly, s.ph.handleProvisionCatalog},
		{"POST /api/provision/refresh", userOnly, s.ph.handleProvisionRefresh},
		// slice 2: adding a host
		{"POST /api/provisioner/plan", userOnly, s.ph.handlePeerPlan},
		{"POST /api/provisioner/jobs", userOnly, s.ph.handlePeerJobCreate},
		{"GET /api/provisioner/job", userOnly, s.ph.handlePeerJob},
		{"POST /api/provisioner/job/retry", userOnly, s.ph.handlePeerJobRetry},
		{"POST /api/provisioner/job/cleanup", userOnly, s.ph.handlePeerJobCleanup},
		{"POST /api/provision/plan", userOnly, s.ph.handleProvisionPlan},
		{"POST /api/provision", userOnly, s.ph.handleProvisionCreate},
		{"GET /api/provision/jobs/{id}", userOnly, s.ph.handleProvisionJob},
		{"POST /api/provision/jobs/{id}/retry", userOnly, s.ph.handleProvisionJobRetry},
		{"POST /api/provision/jobs/{id}/cleanup", userOnly, s.ph.handleProvisionJobCleanup},
		{"POST /api/provision/jobs/{id}/change", userOnly, s.ph.handleProvisionJobChange},
		// slice 3: the hosts built, their spend, and destroy
		{"GET /api/provisioner/hosts", userOnly, s.ph.handlePeerHosts},
		{"POST /api/provisioner/host/destroy", userOnly, s.ph.handlePeerHostDestroy},
		{"POST /api/provisioner/host/hold", userOnly, s.ph.handlePeerHostHold},
		{"POST /api/provisioner/host/fetch", userOnly, s.handlePeerHostFetch},
		// waking a stopped worker (issue #66)
		{"POST /api/provisioner/host/start", userOnly, s.ph.handlePeerHostStart},
		{"POST /api/provisioner/host/stop", userOnly, s.ph.handlePeerHostStop},
		{"POST /api/provision/hosts/{name}/start", agentOK, s.handleProvisionHostStart},
		{"POST /api/provision/hosts/{name}/stop", agentOK, s.handleProvisionHostStop},
		{"GET /api/provision/wake", userOnly, s.handleProvisionWake},
		{"GET /api/provision/hosts", userOnly, s.ph.handleProvisionHosts},
		{"POST /api/provision/hosts/{name}/destroy", userOnly, s.ph.handleProvisionHostDestroy},
	}
}
