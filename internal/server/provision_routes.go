package server

// provisionRouteTable is the peer's and the hub's routes. Every one is the
// user role only (userOnly), but for starting and stopping a worker, which a
// coordinator may do too: TestProvisionRoutesAreUserOnly keeps it so.
func (s *Server) provisionRouteTable() []route {
	return []route{
		{"GET /api/provisioner/preflight", s.ph.HandlePeerPreflight},
		{"GET /api/provisioner/catalog", s.ph.HandlePeerCatalog},
		{"GET /api/provision/nodes", s.ph.HandleProvisionNodes},
		{"GET /api/provision/catalog", s.ph.HandleProvisionCatalog},
		{"POST /api/provision/refresh", s.ph.HandleProvisionRefresh},
		// slice 2: adding a host
		{"POST /api/provisioner/plan", s.ph.HandlePeerPlan},
		{"POST /api/provisioner/jobs", s.ph.HandlePeerJobCreate},
		{"GET /api/provisioner/job", s.ph.HandlePeerJob},
		{"POST /api/provisioner/job/retry", s.ph.HandlePeerJobRetry},
		{"POST /api/provisioner/job/cleanup", s.ph.HandlePeerJobCleanup},
		{"POST /api/provision/plan", s.ph.HandleProvisionPlan},
		{"POST /api/provision", s.ph.HandleProvisionCreate},
		{"GET /api/provision/jobs/{id}", s.ph.HandleProvisionJob},
		{"POST /api/provision/jobs/{id}/retry", s.ph.HandleProvisionJobRetry},
		{"POST /api/provision/jobs/{id}/cleanup", s.ph.HandleProvisionJobCleanup},
		{"POST /api/provision/jobs/{id}/change", s.ph.HandleProvisionJobChange},
		// slice 3: the hosts built, their spend, and destroy
		{"GET /api/provisioner/hosts", s.ph.HandlePeerHosts},
		{"POST /api/provisioner/host/destroy", s.ph.HandlePeerHostDestroy},
		{"POST /api/provisioner/host/hold", s.ph.HandlePeerHostHold},
		{"POST /api/provisioner/host/fetch", s.handlePeerHostFetch},
		// waking a stopped worker (issue #66)
		{"POST /api/provisioner/host/start", s.ph.HandlePeerHostStart},
		{"POST /api/provisioner/host/stop", s.ph.HandlePeerHostStop},
		{"POST /api/provision/hosts/{name}/start", s.handleProvisionHostStart},
		{"POST /api/provision/hosts/{name}/stop", s.handleProvisionHostStop},
		{"GET /api/provision/wake", s.handleProvisionWake},
		{"GET /api/provision/hosts", s.ph.HandleProvisionHosts},
		{"POST /api/provision/hosts/{name}/destroy", s.ph.HandleProvisionHostDestroy},
	}
}
