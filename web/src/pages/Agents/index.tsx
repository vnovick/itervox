import PageMeta from '../../components/common/PageMeta';
import { Link, useSearchParams } from 'react-router';
import { useHashScroll } from '../../hooks/useHashScroll';
import { ModelsCard } from '../Settings/ModelsCard';
import { ProfilesCard } from '../Settings/ProfilesCard';
import { ReviewerCard } from '../Settings/ReviewerCard';
import { useSettingsPageData } from '../Settings/useSettingsPageData';
import { CrewRoster } from './crew/CrewRoster';
import { useOutcomes } from '../../queries/outcomes';
import { recordFor, trackRecord } from './trackRecord';
import { useMemo } from 'react';

export default function Agents() {
  const {
    profileDefs,
    availableModels,
    supportedAgentActions,
    trackerStateOptions,
    reviewerProfile,
    autoReview,
    autoClearWorkspace,
    reviewerProfileOptions,
    upsertProfile,
    deleteProfile,
    setReviewerConfig,
  } = useSettingsPageData();
  // The command palette links here: #profile-<name> scrolls to a profile's
  // row, ?editProfile=<name> opens its editor.
  const [searchParams] = useSearchParams();
  const editProfile = searchParams.get('editProfile') ?? undefined;
  // Every profile's last 7 days, in every mode (crew mode's cards share it).
  const { data: outcomes } = useOutcomes('7d');
  const records = useMemo(() => {
    if (!outcomes) return undefined;
    const rows = outcomes.profiles ?? [];
    return Object.fromEntries(
      Object.keys(profileDefs).map((name) => [name, trackRecord(recordFor(name, rows))]),
    );
  }, [outcomes, profileDefs]);
  useHashScroll(Object.keys(profileDefs).length);

  return (
    <>
      <PageMeta
        title="Itervox | Agents"
        description="Itervox agent management — profiles, reviewer behavior, and execution capacity"
      />
      <div className="page-container">
        <div className="page-header">
          <h1 className="page-title">Agents</h1>
          <p className="text-theme-text-secondary text-sm">
            Manage agent profiles, reviewer behavior, and execution capacity. Profiles remain synced
            with <code className="font-mono text-[13px]">WORKFLOW.md</code>.
          </p>
        </div>

        <CrewRoster profileDefs={profileDefs} />

        <ProfilesCard
          headingId="section-profiles"
          profileDefs={profileDefs}
          onUpsert={upsertProfile}
          onDelete={deleteProfile}
          availableModels={availableModels}
          supportedAgentActions={supportedAgentActions}
          trackerStates={trackerStateOptions}
          focusProfileName={editProfile}
          records={records}
          recordWindow="7 days"
        />

        <div className="grid gap-4 lg:grid-cols-2">
          <section
            aria-labelledby="section-reviewer"
            className="glass-panel flex min-w-0 flex-col gap-3 rounded-[26px] px-5 py-[18px]"
          >
            <h2 id="section-reviewer" className="text-theme-text text-base font-semibold">
              Code Review Agent
            </h2>
            <ReviewerCard
              reviewerProfile={reviewerProfile}
              autoReview={autoReview}
              autoClearWorkspace={autoClearWorkspace}
              availableProfiles={reviewerProfileOptions}
              onSave={setReviewerConfig}
            />
            {/* CORE-093 — Capacity moved to Settings, next to Retries. */}
            <p className="text-theme-muted text-xs">
              Max concurrent agents is set under{' '}
              <Link
                to="/settings#section-capacity"
                className="text-theme-accent-text underline underline-offset-2"
              >
                Settings → Capacity
              </Link>
              .
            </p>
          </section>

          <div className="min-w-0">
            <ModelsCard headingId="section-models" availableModels={availableModels || {}} />
          </div>
        </div>
      </div>
    </>
  );
}
