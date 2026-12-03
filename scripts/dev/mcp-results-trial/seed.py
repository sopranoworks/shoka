"""Seed the trial project over MCP, from inside the container: documents with a history written by two
different agents (so `who changed it last` has an answer), a deleted file, a config file.
usage: seed.py URL"""
import sys
sys.path.insert(0, "/opt/trial")
from mcp import MCP

NS, PROJ = "docs", "handbook"
alice, bob = MCP(sys.argv[1], "alice-agent"), MCP(sys.argv[1], "bob-agent")


def w(m, path, text):
    m.call("write_file", namespace=NS, project_name=PROJ, path=path, content=text)


alice.call("create_project", namespace=NS, project_name=PROJ)
w(alice, "README.md", "# Handbook\n\nThe team handbook: policies, runbooks, plans.\n")
w(alice, "policies/backup.md", "# Backup policy\n\nBackups run nightly and are kept for 14 days.\nA restore is rehearsed every quarter.\n")
w(alice, "policies/rollback.md", "# Rollback policy\n\nThe rollback window is 72 hours after a release.\nAfter that a fix goes forward, not back.\n")
w(alice, "policies/deploys.md", "# Deploy policy\n\nDeploys happen on weekdays. A release can be rolled back; see the rollback policy for how long.\n")
w(alice, "policies/retention.md", "# Log retention\n\nApplication logs: retention is 30 days.\nAudit logs are kept longer.\n")
w(alice, "runbooks/oncall.md", "# On-call\n\nThe on-call rotation changes on Mondays. Page the primary first.\n")
w(alice, "runbooks/retention-cleanup.md", "# Retention cleanup\n\nThe cleanup job enforces the log retention period: delete anything older than 30 days.\nRun it from the ops host.\n")
w(alice, "runbooks/restore.md", "# Restore a backup\n\nStop the service, restore the newest backup, start the service.\n")
w(alice, "plans/q2.md", "# Q2 plan\n\nStabilise search.\n")
w(alice, "plans/q3.md", "# Q3 plan (draft)\n\nShip the librarian.\nRevisit retention.\n")
w(bob, "plans/q3.md", "# Q3 plan\n\nShip the librarian.\nRevisit retention.\nHire a second operator.\n")
w(alice, "plans/old-roadmap.md", "# Old roadmap\n\n1. Foundations\n2. Search\n3. Librarian\n")
w(alice, "config/limits.md", "limit: 10\n")
w(alice, "notes/ideas.md", "# Ideas\n\n- shorter results\n- fewer tokens\n")
bob.call("delete_file", namespace=NS, project_name=PROJ, path="plans/old-roadmap.md")
print("seeded")
