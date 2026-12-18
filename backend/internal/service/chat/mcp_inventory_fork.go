package chat

import "github.com/aoagents/agent-orchestrator/backend/internal/ports"

func (c *Controller) initialClaudeMCPServersLocked(updates []ports.ChatMCPServer) []ports.ChatMCPServer {
	present := make(map[string]bool, len(updates))
	filtered := make([]ports.ChatMCPServer, 0, len(updates))
	for _, update := range updates {
		present[update.Name] = true
		if c.mcpServerSeenRevision[update.Name] == 0 {
			filtered = append(filtered, update)
		}
	}
	order := c.mcpServerOrder[:0]
	for _, name := range c.mcpServerOrder {
		if !present[name] && c.mcpServerSeenRevision[name] == 0 {
			delete(c.mcpServers, name)
			continue
		}
		order = append(order, name)
	}
	c.mcpServerOrder = order
	return filtered
}
