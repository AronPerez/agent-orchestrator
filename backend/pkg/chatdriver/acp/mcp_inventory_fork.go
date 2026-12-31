package acp

func completeClaudeMCPInventory(reported []claudeToolServer) bool {
	if reported == nil {
		return false
	}
	for _, server := range reported {
		if server.Name == "" {
			return false
		}
		switch server.Status {
		case "connected", "pending", "needs-auth", "failed", "disabled":
		default:
			return false
		}
	}
	return true
}
