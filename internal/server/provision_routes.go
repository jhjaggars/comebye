package server

// provisionRouteTable is the peer's and the hub's routes. Every one is the
// user role only (userOnly), but for starting and stopping a worker, which a
// coordinator may do too: TestProvisionRoutesAreUserOnly keeps it so.
func (s *Server) provisionRouteTable() []route {
	return []route{
		{"GET /api/provisioner/preflight", userOnly, s.ph.HandlePeerPreflight},
		{"GET /api/provisioner/catalog", userOnly, s.ph.HandlePeerCatalog},
		{"GET /api/provision/nodes", userOnly, s.ph.HandleProvisionNodes},
		{"GET /api/provision/catalog", userOnly, s.ph.HandleProvisionCatalog},
		{"POST /api/provision/refresh", userOnly, s.ph.HandleProvisionRefresh},
		// slice 2: adding a host
		{"POST /api/provisioner/plan", userOnly, s.ph.HandlePeerPlan},
		{"POST /api/provisioner/jobs", userOnly, s.ph.HandlePeerJobCreate},
		{"GET /api/provisioner/job", userOnly, s.ph.HandlePeerJob},
		{"POST /api/provisioner/job/retry", userOnly, s.ph.HandlePeerJobRetry},
		{"POST /api/provisioner/job/cleanup", userOnly, s.ph.HandlePeerJobCleanup},
		{"POST /api/provision/plan", userOnly, s.ph.HandleProvisionPlan},
		{"POST /api/provision", userOnly, s.ph.HandleProvisionCreate},
		{"GET /api/provision/jobs/{id}", userOnly, s.ph.HandleProvisionJob},
		{"POST /api/provision/jobs/{id}/retry", userOnly, s.ph.HandleProvisionJobRetry},
		{"POST /api/provision/jobs/{id}/cleanup", userOnly, s.ph.HandleProvisionJobCleanup},
		{"POST /api/provision/jobs/{id}/change", userOnly, s.ph.HandleProvisionJobChange},
		// slice 3: the hosts built, their spend, and destroy
		{"GET /api/provisioner/hosts", userOnly, s.ph.HandlePeerHosts},
		{"POST /api/provisioner/host/destroy", userOnly, s.ph.HandlePeerHostDestroy},
		{"POST /api/provisioner/host/hold", userOnly, s.ph.HandlePeerHostHold},
		{"POST /api/provisioner/host/fetch", userOnly, s.handlePeerHostFetch},
		// waking a stopped worker (issue #66)
		{"POST /api/provisioner/host/start", userOnly, s.ph.HandlePeerHostStart},
		{"POST /api/provisioner/host/stop", userOnly, s.ph.HandlePeerHostStop},
		{"POST /api/provision/hosts/{name}/start", agentOK, s.handleProvisionHostStart},
		{"POST /api/provision/hosts/{name}/stop", agentOK, s.handleProvisionHostStop},
		{"GET /api/provision/wake", userOnly, s.handleProvisionWake},
		{"GET /api/provision/hosts", userOnly, s.ph.HandleProvisionHosts},
		{"POST /api/provision/hosts/{name}/destroy", userOnly, s.ph.HandleProvisionHostDestroy},
	}
}
