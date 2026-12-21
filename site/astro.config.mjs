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
        // Link previews (X, LinkedIn, Slack and others need a raster image).
        { tag: 'meta', attrs: { property: 'og:image', content: 'https://itervox.dev/og-image.png' } },
        { tag: 'meta', attrs: { property: 'og:image:width', content: '1200' } },
        { tag: 'meta', attrs: { property: 'og:image:height', content: '630' } },
        { tag: 'meta', attrs: { name: 'twitter:image', content: 'https://itervox.dev/og-image.png' } },
      ],
      components: {
        // A share row under the getting-started page and every guide.
        Footer: './src/components/DocsFooter.astro',
      },
      // Those pages preview with their own video when shared (src/routeData.ts).
      routeMiddleware: './src/routeData.ts',
      description: 'Hand your backlog to a crew of coding agents. Guides for every part of Itervox, with screenshots.',
      social: [
        { icon: 'github', label: 'GitHub', href: 'https://github.com/vnovick/itervox' },
      ],
      customCss: ['./src/styles/custom.css'],
      // Guides are grouped by what a reader wants to do. Each guide's sidebar
      // label and badge come from its own front matter (sidebar.label,
      // sidebar.badge); site/GUIDE_STYLE.md says how a guide is written.
      // Slugs are URLs: the dashboard, the apps and the READMEs link to them.
      sidebar: [
        {
          label: 'Start here',
          items: [
            { label: 'Get started', slug: 'getting-started' },
            { slug: 'guides/linear-setup' },
            { slug: 'guides/github-issues' },
            { slug: 'guides/local-issues' },
            { slug: 'guides/new-task' },
            { slug: 'guides/tracker-webhooks' },
            { slug: 'guides/windows' },
          ],
        },
        {
          label: 'Watch and steer',
          collapsed: true,
          items: [
            { slug: 'guides/needs-you' },
            { slug: 'guides/now-and-changes' },
            { slug: 'guides/change-review' },
            { slug: 'guides/plan-and-review' },
            { slug: 'guides/sessions' },
            { slug: 'guides/crew-mode' },
            { slug: 'guides/pause-and-feed' },
            { slug: 'guides/command-palette' },
            { slug: 'guides/status-history' },
            { slug: 'guides/system-visibility' },
          ],
        },
        {
          label: 'Work from anywhere',
          collapsed: true,
          items: [
            { slug: 'guides/desktop-app' },
            { slug: 'guides/editor' },
            { slug: 'guides/phone' },
            { slug: 'guides/remote-access' },
            { slug: 'guides/hub' },
            { slug: 'guides/slack' },
            { slug: 'guides/terminal' },
            { slug: 'guides/mcp' },
            { slug: 'guides/claude-code-plugin' },
          ],
        },
        {
          label: 'Set up your agents',
          collapsed: true,
          items: [
            { slug: 'guides/agent-profiles' },
            { slug: 'guides/backends' },
            { slug: 'guides/local-models' },
            { slug: 'guides/backend-health' },
            { slug: 'guides/skills-inventory' },
            { slug: 'guides/packs' },
            { slug: 'guides/memory' },
            { slug: 'guides/project-brief' },
            { slug: 'guides/playbooks' },
            { slug: 'guides/agent-handoff' },
          ],
        },
        {
          label: 'Team up agents',
          collapsed: true,
          items: [
            { slug: 'guides/cross-review' },
            { slug: 'guides/claude-vs-codex-debate' },
            { slug: 'guides/manager' },
            { slug: 'guides/automations' },
            { slug: 'guides/automation-queue' },
            { slug: 'guides/dependency-management' },
            { slug: 'guides/dashboard-deps' },
            { slug: 'guides/stacked-prs' },
            { slug: 'guides/repo-analysis' },
          ],
        },
        {
          label: 'Stay safe',
          collapsed: true,
          items: [
            { slug: 'guides/safety' },
            { slug: 'guides/guardrails' },
            { slug: 'guides/agent-permissions' },
            { slug: 'guides/isolation' },
            { slug: 'guides/lanes' },
            { slug: 'guides/signed-checks' },
            { slug: 'guides/evidence' },
            { slug: 'guides/security' },
          ],
        },
        {
          label: 'CI and deployment',
          collapsed: true,
          items: [
            { slug: 'guides/ci' },
            { slug: 'guides/referee' },
            { slug: 'guides/agents-in-ci' },
            { slug: 'guides/pipeline-guard-demo' },
            { slug: 'guides/deployment' },
            { slug: 'guides/deploy-vercel' },
          ],
        },
        {
          label: 'Upgrade',
          collapsed: true,
          items: [
            { slug: 'guides/whats-new-v034' },
            { slug: 'guides/whats-new-v033' },
            { slug: 'guides/whats-new-v030' },
            { slug: 'guides/whats-new-v020' },
            { slug: 'guides/settings-migration' },
            { slug: 'guides/migration-v01-to-v02' },
            { slug: 'guides/migrate-from-omp' },
          ],
        },
        {
          label: 'Reference',
          collapsed: true,
          items: [
            { label: 'Configuration', slug: 'configuration' },
            { label: 'CLI', slug: 'cli' },
            { label: 'API', slug: 'api-reference' },
            { slug: 'guides/orchestrated-coding' },
            { slug: 'guides/manual-testing' },
          ],
        },
      ],
    }),
  ],
});
