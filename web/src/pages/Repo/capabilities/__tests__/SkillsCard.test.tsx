import { render, screen, fireEvent } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { SkillsCard } from '../SkillsCard';
import { UsageSection } from '../../usage/UsageSection';

const skillMocks = vi.hoisted(() => ({
  useSkillsInventory: vi.fn(),
  useSkillsIssues: vi.fn(),
  useSkillsScan: vi.fn(),
  useSkillsFix: vi.fn(),
  useSkillsAnalytics: vi.fn(),
  useSkillsAnalyticsRecommendations: vi.fn(),
}));

vi.mock('../../../../queries/skills', () => skillMocks);

const scanMutate = vi.fn();
const fixMutate = vi.fn();

const inventory = {
  ScanTime: '2026-05-07T10:00:00Z',
  Skills: [
    {
      Name: 'graphify',
      Description: 'Build a knowledge graph.',
      Provider: 'codex',
      Source: 'user-codex',
      FilePath: '/skills/graphify/SKILL.md',
      ApproxTokens: 1200,
      TriggerPatterns: ['/graphify'],
    },
  ],
  Subagents: [
    {
      Name: 'code-reviewer',
      Description: 'Reviews diffs.',
      Tools: ['Read', 'Grep'],
      Model: 'sonnet',
      Provider: 'claude',
      Source: 'project',
      FilePath: '/repo/.claude/agents/code-reviewer.md',
      ApproxTokens: 300,
    },
  ],
  Plugins: [
    {
      Name: 'github-tools',
      Provider: 'codex',
      Source: 'plugin:github',
      ApproxTokens: 800,
      Skills: [],
      Hooks: [],
    },
  ],
  MCPServers: [{ Name: 'github', Transport: 'stdio', Command: 'gh mcp', Source: 'project' }],
  Hooks: [
    {
      Event: 'PostToolUse',
      Matcher: 'Bash',
      Command: 'pnpm format',
      Provider: 'claude',
      Source: 'marketplace:hooks',
      ApproxTokens: 120,
    },
  ],
  Instructions: [
    {
      Name: 'CLAUDE.md',
      Provider: 'claude',
      Scope: 'project',
      FilePath: '/repo/CLAUDE.md',
      ApproxTokens: 500,
    },
  ],
  Issues: [],
};

beforeEach(() => {
  scanMutate.mockReset();
  fixMutate.mockReset();
  skillMocks.useSkillsInventory.mockReturnValue({ data: inventory, isLoading: false, error: null });
  skillMocks.useSkillsIssues.mockReturnValue({
    data: [
      {
        ID: 'UNUSED_PROFILE',
        Severity: 'warn',
        Title: 'Unused profile',
        Description: 'Profile has not run recently.',
        Affected: ['old-profile'],
        Fix: {
          Label: 'Disable profile',
          Action: 'edit-yaml',
          Target: 'agent.profiles.old-profile.enabled',
          Destructive: false,
        },
      },
    ],
  });
  skillMocks.useSkillsScan.mockReturnValue({ mutate: scanMutate, isPending: false });
  skillMocks.useSkillsFix.mockReturnValue({ mutate: fixMutate, isPending: false });
  skillMocks.useSkillsAnalytics.mockReturnValue({ data: null, isLoading: false });
  skillMocks.useSkillsAnalyticsRecommendations.mockReturnValue({ data: [] });
});

describe('SkillsCard (Repo Analysis → Capabilities)', () => {
  it('renders loading and error states', () => {
    skillMocks.useSkillsInventory.mockReturnValue({ data: null, isLoading: true, error: null });
    const { rerender } = render(<SkillsCard />);
    expect(screen.getByText(/loading skills inventory/i)).toBeInTheDocument();

    skillMocks.useSkillsInventory.mockReturnValue({
      data: null,
      isLoading: false,
      error: new Error('offline'),
    });
    rerender(<SkillsCard />);
    expect(screen.getByText(/failed to load skills inventory/i)).toBeInTheDocument();
  });

  it('explains the profile reference rules when expanded', () => {
    skillMocks.useSkillsIssues.mockReturnValue({
      data: [
        {
          ID: 'MISSING_SUBAGENT_REF',
          Severity: 'warn',
          Title: 'Profile "impl" references unknown subagent "ghost"',
          Description: 'No subagent named ghost.',
          Affected: ['impl', 'ghost'],
        },
        {
          ID: 'MISSING_SKILL_REF',
          Severity: 'warn',
          Title: 'Profile "impl" references unknown skill "verify"',
          Description: 'No skill named verify.',
          Affected: ['impl', 'verify'],
        },
        {
          ID: 'USER_SCOPE_REF_ON_SSH',
          Severity: 'info',
          Title: 'Profile "impl" references skill "notes" that only exists outside the repository',
          Description: 'Only in user scope.',
          Affected: ['impl', 'notes'],
        },
      ],
    });
    render(<SkillsCard />);

    fireEvent.click(screen.getByText('Profile "impl" references unknown subagent "ghost"'));
    expect(
      screen.getByText(/Add the definition as \.claude\/agents\/<name>\.md/),
    ).toBeInTheDocument();
    fireEvent.click(screen.getByText('Profile "impl" references unknown skill "verify"'));
    expect(
      screen.getByText(/Check the name for a typo against the Skills list/),
    ).toBeInTheDocument();
    fireEvent.click(
      screen.getByText(
        'Profile "impl" references skill "notes" that only exists outside the repository',
      ),
    );
    expect(screen.getByText(/so it travels with the repo/)).toBeInTheDocument();
    expect(screen.getByText(/Codex reads no skills from the repository/)).toBeInTheDocument();
  });

  it('offers a first scan when inventory is unavailable', () => {
    skillMocks.useSkillsInventory.mockReturnValue({ data: null, isLoading: false, error: null });

    render(<SkillsCard />);

    fireEvent.click(screen.getByRole('button', { name: /run first scan/i }));
    expect(scanMutate).toHaveBeenCalledTimes(1);
  });

  it('renders inventory counts, expands skills, and applies non-destructive fixes', () => {
    render(<SkillsCard />);

    expect(screen.getByText('Inventory')).toBeInTheDocument();
    expect(screen.getByText('Recommendations')).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: /skills/i }));
    expect(screen.getByText('graphify')).toBeInTheDocument();
    expect(screen.getByText(/Codex \(user\)/)).toBeInTheDocument();

    fireEvent.click(screen.getByText('Unused profile'));
    expect(screen.getByText('How to optimize')).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: /disable profile/i }));
    expect(fixMutate).toHaveBeenCalledWith({
      issueID: 'UNUSED_PROFILE',
      fix: {
        Label: 'Disable profile',
        Action: 'edit-yaml',
        Target: 'agent.profiles.old-profile.enabled',
        Destructive: false,
      },
    });
  });

  it('shows a partial scan warning when inventory includes scanner errors', () => {
    skillMocks.useSkillsInventory.mockReturnValue({
      data: {
        ...inventory,
        Partial: true,
        ScanError: 'codex scanner failed',
      },
      isLoading: false,
      error: null,
    });

    render(<SkillsCard />);

    expect(screen.getByText(/partial inventory/i)).toBeInTheDocument();
    expect(screen.getByText(/codex scanner failed/i)).toBeInTheDocument();
  });

  it('shows a current scan status next to the scan timestamp', () => {
    render(<SkillsCard />);

    expect(screen.getByText(/tracked files current/i)).toBeInTheDocument();
    expect(screen.getByText(/last scanned/i)).toBeInTheDocument();
  });

  it('shows a stale scan status when tracked files changed', () => {
    skillMocks.useSkillsInventory.mockReturnValue({
      data: {
        ...inventory,
        Stale: true,
      },
      isLoading: false,
      error: null,
    });

    render(<SkillsCard />);

    expect(screen.getByText(/^stale$/i)).toBeInTheDocument();
    expect(
      screen.getByText(/tracked config or inventory files changed since the last scan/i),
    ).toBeInTheDocument();
  });

  it('expands every inventory section and renders duplicate MCP as advisory only', () => {
    skillMocks.useSkillsIssues.mockReturnValue({
      data: [
        {
          ID: 'DUPLICATE_MCP',
          Severity: 'warn',
          Title: 'Duplicate MCP',
          Description: 'Duplicate server registration.',
          Affected: ['github'],
        },
      ],
    });

    render(<SkillsCard />);

    fireEvent.click(screen.getByRole('button', { name: /subagents/i }));
    expect(screen.getByText('@agent-code-reviewer')).toBeInTheDocument();
    expect(screen.getByText(/project · sonnet · Read, Grep · 300 tok/)).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: /plugins/i }));
    expect(screen.getByText('github-tools')).toBeInTheDocument();
    expect(screen.getByText(/Plugin \(github\)/)).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: /mcp servers/i }));
    expect(screen.getByText('github')).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: /hooks/i }));
    expect(screen.getByText('PostToolUse')).toBeInTheDocument();
    expect(screen.getByText(/Marketplace \(hooks\)/)).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: /instructions/i }));
    expect(screen.getByText('/repo/CLAUDE.md')).toBeInTheDocument();

    fireEvent.click(screen.getByText('Duplicate MCP'));
    expect(screen.queryByRole('button', { name: /remove duplicates/i })).not.toBeInTheDocument();
  });

  it('shows omp commands, extensions and plugin versions as capability sections', () => {
    skillMocks.useSkillsInventory.mockReturnValue({
      data: {
        ...inventory,
        Commands: [{ Name: 'sitrep', Provider: 'omp', Source: 'project-omp', ApproxTokens: 40 }],
        Extensions: [
          {
            Name: 'guard',
            Provider: 'omp',
            Source: 'project-omp',
            Scope: 'project',
            FilePath: '/repo/.omp/extensions/guard.ts',
            NoTrustStep: true,
          },
        ],
        Plugins: [
          {
            Name: 'code-review@official',
            Version: '1.2.0',
            Provider: 'omp',
            Source: 'user-omp',
            ApproxTokens: 0,
          },
        ],
      },
      isLoading: false,
      error: null,
    });

    render(<SkillsCard />);

    fireEvent.click(screen.getByRole('button', { name: /commands/i }));
    expect(screen.getByRole('list', { name: 'Commands' })).toBeInTheDocument();
    expect(screen.getByText('/sitrep')).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: /extensions/i }));
    expect(screen.getByText('guard')).toBeInTheDocument();
    expect(screen.getByText('loads without a trust step')).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: /plugins/i }));
    expect(screen.getByText('code-review@official')).toBeInTheDocument();
    expect(screen.getByText('omp (user) · v1.2.0')).toBeInTheDocument();
    expect(screen.queryByTestId('budget-bar-commands')).not.toBeInTheDocument();
  });

  it('guards destructive fixes with confirmation when backend marks a fix destructive', () => {
    skillMocks.useSkillsIssues.mockReturnValue({
      data: [
        {
          ID: 'CUSTOM_DESTRUCTIVE',
          Severity: 'warn',
          Title: 'Dangerous cleanup',
          Description: 'Synthetic destructive fix.',
          Affected: ['custom'],
          Fix: {
            Label: 'Delete file',
            Action: 'delete-file',
            Target: '/tmp/custom',
            Destructive: true,
          },
        },
      ],
    });
    // Confirmed in the row, never with window.confirm (the desktop app's
    // webview answers it "no" without showing anything).
    const confirmSpy = vi.spyOn(window, 'confirm');

    render(<SkillsCard />);

    fireEvent.click(screen.getByText('Dangerous cleanup'));
    fireEvent.click(screen.getByRole('button', { name: /delete file/i }));
    expect(fixMutate).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole('button', { name: /cancel/i }));
    expect(fixMutate).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole('button', { name: /delete file/i }));
    fireEvent.click(screen.getByRole('button', { name: 'Yes, apply it' }));
    expect(confirmSpy).not.toHaveBeenCalled();
    expect(fixMutate).toHaveBeenCalledWith({
      issueID: 'CUSTOM_DESTRUCTIVE',
      fix: {
        Label: 'Delete file',
        Action: 'delete-file',
        Target: '/tmp/custom',
        Destructive: true,
      },
    });
  });

  // #200: runtime analytics moved from the card to Repo Analysis → Runtime
  // usage; the same assertions run against that section.
  it('shows runtime analytics when log evidence exists', () => {
    skillMocks.useSkillsAnalytics.mockReturnValue({
      isLoading: false,
      data: {
        GeneratedAt: '2026-05-07T10:10:00Z',
        SkillStats: [{ CapabilityID: 'skill:graphify', RuntimeVerified: true }],
        HookStats: [{ CapabilityID: 'hook:format', RuntimeLoads: 2 }],
        ProfileCosts: [],
        Recommendations: [],
      },
    });
    skillMocks.useSkillsAnalyticsRecommendations.mockReturnValue({
      data: [
        {
          ID: 'BLOATED_PROFILE',
          Severity: 'warn',
          Title: 'Large profile',
          Description: 'Profile loads many tools.',
          Affected: ['default'],
        },
      ],
    });

    render(<UsageSection />);

    expect(screen.getByText(/skills runtime-verified/i)).toBeInTheDocument();
    expect(
      screen.getByText((_, element) => element?.textContent === '1 hooks with activity'),
    ).toBeInTheDocument();
    expect(screen.queryByText(/hook events seen/i)).not.toBeInTheDocument();
    expect(screen.getByText('Large profile')).toBeInTheDocument();
  });
});
