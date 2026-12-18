import { fileURLToPath } from 'node:url';
import { defineConfig } from 'astro/config';
import starlight from '@astrojs/starlight';

// The Itervox look (tokens, surfaces, the Starlight colour map, the logo)
// comes from the @itervox/ui package in ../web/packages/ui. The build reads
// it like any file; the dev server only serves files it is allowed to.
const uiPackage = fileURLToPath(new URL('../web/packages/ui', import.meta.url));
// The landing page's live Floor comes from the pixel-crew package's source,
// like the dashboard's (../web/packages/pixel-crew).
const pixelCrew = fileURLToPath(new URL('../web/packages/pixel-crew/src', import.meta.url));

export default defineConfig({
  site: 'https://itervox.dev',
  vite: {
    resolve: { alias: { '@itervox/pixel-crew': pixelCrew } },
    server: { fs: { allow: ['.', uiPackage, pixelCrew] } },
  },
  integrations: [
    starlight({
      title: 'Itervox',
      logo: {
        src: '../web/packages/ui/brand/mark.svg',
        alt: '',
      },
      favicon: '/favicon.svg',
      head: [
        { tag: 'link', attrs: { rel: 'apple-touch-icon', href: '/logo/apple-touch-icon.png' } },
        { tag: 'meta', attrs: { name: 'theme-color', content: '#080c17' } },
      ],
      description: 'Autonomous agents that narrate the fix. From issue to PR, every step visible.',
      social: [
        { icon: 'github', label: 'GitHub', href: 'https://github.com/vnovick/itervox' },
      ],
      customCss: ['./src/styles/custom.css'],
      sidebar: [
        { label: 'Getting Started', slug: 'getting-started' },
        { label: 'Configuration', slug: 'configuration' },
        {
          label: 'Guides',
          items: [
            { label: "What's New in v0.3.4 (upgrading from v0.3.3)", slug: 'guides/whats-new-v034' },
            { label: "What's New in v0.3.3 (upgrading from v0.3.1)", slug: 'guides/whats-new-v033' },
            { label: "What's New in v0.3 (upgrading from v0.2.1)", slug: 'guides/whats-new-v030' },
            { label: "What's New in v0.2.0", slug: 'guides/whats-new-v020' },
            { label: 'The Orchestrated Coding Spec', slug: 'guides/orchestrated-coding' },
            { label: 'Migrating v0.1 → v0.2', slug: 'guides/migration-v01-to-v02' },
            { label: 'Moving settings out of WORKFLOW.md', slug: 'guides/settings-migration' },
            { label: 'Migrate from Oh My Pi (omp)', slug: 'guides/migrate-from-omp' },
            { label: 'Linear Setup', slug: 'guides/linear-setup' },
            { label: 'GitHub Issues', slug: 'guides/github-issues' },
            { label: 'Local issues', slug: 'guides/local-issues' },
            { label: 'New task', slug: 'guides/new-task' },
            { label: 'Tracker webhooks', slug: 'guides/tracker-webhooks' },
            { label: 'Agent Profiles', slug: 'guides/agent-profiles' },
            { label: 'Cross-review preset', slug: 'guides/cross-review' },
            { label: 'Agent Handoff', slug: 'guides/agent-handoff' },
            { label: 'Claude vs Codex Debate', slug: 'guides/claude-vs-codex-debate' },
            { label: 'Agent backends (OpenCode, Cursor, custom)', slug: 'guides/backends' },
            { label: 'Local models (colibri)', slug: 'guides/local-models' },
            { label: 'Backend health and fallback', slug: 'guides/backend-health' },
            { label: 'Automations', slug: 'guides/automations' },
            { label: 'Automation Queue', slug: 'guides/automation-queue' },
            { label: 'Dependency Management', slug: 'guides/dependency-management' },
            { label: 'Stacked pull requests', slug: 'guides/stacked-prs' },
            { label: 'Dashboard Deps Tab', slug: 'guides/dashboard-deps' },
            { label: 'Issue Status History', slug: 'guides/status-history' },
            { label: 'Skills Inventory', slug: 'guides/skills-inventory' },
            { label: 'Repo Analysis', slug: 'guides/repo-analysis' },
            { label: 'Memory', slug: 'guides/memory' },
            { label: 'Project brief', slug: 'guides/project-brief' },
            { label: 'Playbooks, decisions & steering', slug: 'guides/playbooks' },
            { label: 'Packs', slug: 'guides/packs' },
            { label: 'Safety', slug: 'guides/safety' },
            { label: 'Security & access tokens', slug: 'guides/security' },
            { label: 'Remote Access & Mobile', slug: 'guides/remote-access' },
            { label: 'Sessions panel', slug: 'guides/sessions' },
            { label: 'Needs you', slug: 'guides/needs-you' },
            { label: 'Desktop app (macOS, Linux, Windows)', slug: 'guides/desktop-app' },
            { label: 'Running on Windows', slug: 'guides/windows' },
            { label: 'The hub (one URL)', slug: 'guides/hub' },
            { label: 'Slack (through the hub)', slug: 'guides/slack' },
            { label: 'Your phone (web app & push)', slug: 'guides/phone' },
            { label: 'Working from the terminal', slug: 'guides/terminal' },
            { label: 'Pause dispatch & event feed', slug: 'guides/pause-and-feed' },
            { label: 'Now & Changes', slug: 'guides/now-and-changes' },
            { label: 'Command palette', slug: 'guides/command-palette' },
            { label: 'Plan and review an issue', slug: 'guides/plan-and-review' },
            { label: 'Crew mode', slug: 'guides/crew-mode' },
            { label: 'Review changes', slug: 'guides/change-review' },
            { label: 'System visibility', slug: 'guides/system-visibility' },
            { label: 'MCP server (Claude Code, Codex)', slug: 'guides/mcp' },
            { label: 'Claude Code plugin', slug: 'guides/claude-code-plugin' },
            { label: 'Agent Permissions & Repo Rules', slug: 'guides/agent-permissions' },
            { label: 'Guardrails', slug: 'guides/guardrails' },
            { label: 'Lanes (pipeline changes)', slug: 'guides/lanes' },
            { label: 'Signed checks', slug: 'guides/signed-checks' },
            { label: 'Evidence report', slug: 'guides/evidence' },
            { label: 'Running in CI (GitHub Actions)', slug: 'guides/ci' },
            { label: 'referee (agents in CI, any harness)', slug: 'guides/referee' },
            { label: 'Agents in CI: fix the build, not the pipeline', slug: 'guides/agents-in-ci' },
            { label: 'Pipeline-guard demo', slug: 'guides/pipeline-guard-demo' },
            { label: 'Process isolation', slug: 'guides/isolation' },
            { label: 'Deploying on a Cloud VM', slug: 'guides/deployment' },
            { label: 'Why Vercel Is Not Suitable', slug: 'guides/deploy-vercel' },
            { label: 'Manual Testing Guide', slug: 'guides/manual-testing' },
          ],
        },
        { label: 'CLI Reference', slug: 'cli' },
        { label: 'API Reference', slug: 'api-reference' },
      ],
    }),
  ],
});
