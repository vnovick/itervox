import { useMemo, useState } from 'react';
import { ApiError } from '../../../auth/apiRequest';
import { UnauthorizedError } from '../../../auth/UnauthorizedError';
import { usePlaybooks } from '../../../queries/playbooks';
import { useCreateTask, useTaskTemplates } from '../../../queries/tasks';
import { useItervoxStore } from '../../../store/itervoxStore';
import type { TaskTemplate } from '../../../types/schemas';
import { EMPTY_PROFILES } from '../../../utils/constants';
import { openIssuePlan } from '../../../utils/openIssuePlan';
import { Button } from '../../ui/button';
import { Input } from '../../ui/Input';
import { Select } from '../../ui/Select';
import { Composer } from '../composer/Composer';
import { useAttachmentDrafts } from '../composer/useAttachmentDrafts';
import { NewTaskOptions } from './NewTaskOptions';
import {
  buildTaskRequest,
  draftFromTemplate,
  EMPTY_DRAFT,
  templateVars,
  type FieldErrors,
  type TaskDraft,
} from './newTaskModel';
import { SaveTaskTemplate } from './SaveTaskTemplate';
import { TaskField } from './TaskField';
import { TaskTemplateVars } from './TaskTemplateVars';

const EMPTY_TEMPLATES: readonly TaskTemplate[] = [];
const EMPTY_NAMES: readonly string[] = [];

/** Maps a create error onto the form: the server's field, else the form. */
function errorsFrom(err: unknown): FieldErrors {
  if (err instanceof ApiError) {
    const field = err.field && err.field !== '' ? err.field : 'form';
    return { [field === 'template' ? 'form' : field]: err.message };
  }
  return { form: err instanceof Error ? err.message : 'The task could not be created.' };
}

/** How a task is created: left for the next poll, planned first, or started now. */
type CreateMode = 'create' | 'plan' | 'start';

const NO_PLANNER =
  'No planner is configured: set agent.planner_profile, agent.reviewer_profile or agent.command.';

/**
 * #251 — the New task form: a title, custom instructions (Markdown, with
 * pasted or dropped screenshots, logs and long text as attached files),
 * where the task lives, and optionally a profile, backend, playbook and
 * base branch. A saved template pre-fills it; its `{{var}}` placeholders
 * get an input each. "Create" leaves the task in the first active state;
 * "Create and plan" makes it wait for an approved plan (in the first
 * backlog state when the daemon has one), starts drafting the plan in the
 * same request and opens its Plan tab; approving the plan starts it.
 * "Create and start" asks the daemon to dispatch it now (slots,
 * guardrails, budgets and dependencies still apply). Plan first is the
 * main action when agent.new_task_plan_first is on or the template says so.
 */

export function NewTaskForm({ onDone }: { onDone: () => void }) {
  const { data: tplData } = useTaskTemplates();
  const { data: pbData } = usePlaybooks();
  const profiles = useItervoxStore((s) => s.snapshot?.availableProfiles ?? EMPTY_PROFILES);
  const templates = tplData?.templates ?? EMPTY_TEMPLATES;
  const localTasks = tplData?.localTasks ?? true;
  const playbooks = useMemo(
    () => (pbData?.enabled ? pbData.playbooks.map((p) => p.name) : EMPTY_NAMES),
    [pbData],
  );
  const create = useCreateTask();
  const drafts = useAttachmentDrafts();
  const planner = tplData?.planner ?? false;
  const [draft, setDraft] = useState<TaskDraft>(EMPTY_DRAFT);
  const [vars, setVars] = useState<Record<string, string>>({});
  const [errors, setErrors] = useState<FieldErrors>({});
  const varNames = useMemo(
    () => templateVars(draft.title, draft.instructions),
    [draft.title, draft.instructions],
  );

  const patch = (p: Partial<TaskDraft>) => {
    setDraft((d) => ({ ...d, ...p }));
  };
  const pickTemplate = (name: string) => {
    const t = templates.find((x) => x.name === name);
    setDraft(t ? draftFromTemplate(t, draft.where) : { ...EMPTY_DRAFT, where: draft.where });
    setVars({});
    setErrors({});
  };
  const planDefault = planner && ((tplData?.planFirst ?? false) || draft.planFirst);
  const submit = (mode: CreateMode) => {
    const { request, errors: found } = buildTaskRequest(draft, vars, mode === 'start', localTasks, {
      plan: mode === 'plan',
      attachments: drafts.ids,
      uploading: drafts.busy,
    });
    setErrors(found);
    if (!request) return;
    create.mutate(request, {
      onSuccess: (res) => {
        setDraft(EMPTY_DRAFT);
        setVars({});
        drafts.clear();
        onDone();
        if (mode === 'plan') {
          // Straight to the conversation with the planner (a draft that did
          // not start is in the toast; the Plan tab still offers Draft plan).
          openIssuePlan(res.identifier);
        }
      },
      onError: (err) => {
        if (!(err instanceof UnauthorizedError)) setErrors(errorsFrom(err));
      },
    });
  };

  return (
    <form
      aria-label="New task"
      className="flex flex-col gap-3"
      onSubmit={(e) => {
        e.preventDefault();
        submit('create');
      }}
    >
      {templates.length > 0 && (
        <TaskField label="Template">
          <Select
            value={draft.template}
            onChange={(e) => {
              pickTemplate(e.target.value);
            }}
          >
            <option value="">No template</option>
            {templates.map((t) => (
              <option key={t.name} value={t.name} title={t.description}>
                {t.name} — {t.title}
              </option>
            ))}
          </Select>
        </TaskField>
      )}
      <TaskField label="Title" error={errors.title}>
        <Input
          value={draft.title}
          invalid={Boolean(errors.title)}
          placeholder="Upgrade lodash"
          onChange={(e) => {
            patch({ title: e.target.value });
          }}
        />
      </TaskField>
      <TaskField
        label="Custom instructions"
        htmlFor="new-task-instructions"
        error={errors.instructions}
        hint="Markdown. The planner and the agent get it with the attached files; editable until the task starts."
      >
        <Composer
          id="new-task-instructions"
          rows={6}
          value={draft.instructions}
          invalid={Boolean(errors.instructions)}
          drafts={drafts}
          placeholder="What should change, and why. Paste the error, a screenshot or a link."
          onChange={(instructions) => {
            patch({ instructions });
          }}
        />
      </TaskField>
      <TaskTemplateVars
        names={varNames}
        values={vars}
        error={errors.vars}
        onChange={(name, value) => {
          setVars((v) => ({ ...v, [name]: value }));
        }}
      />
      <NewTaskOptions
        draft={draft}
        errors={errors}
        profiles={profiles}
        playbooks={playbooks}
        localTasks={localTasks}
        onChange={patch}
      />
      {errors.form && (
        <p role="alert" className="text-theme-danger-text text-[12px]">
          {errors.form}
        </p>
      )}
      <SaveTaskTemplate draft={draft} />
      <div className="flex flex-wrap justify-end gap-2">
        <Button type="submit" size="lg" disabled={create.isPending}>
          Create
        </Button>
        <Button
          variant={planDefault ? 'primary' : undefined}
          size="lg"
          className={planDefault ? 'font-semibold' : undefined}
          disabled={create.isPending || !planner}
          title={
            planner
              ? 'Waits for its plan: the planner drafts one now; answer its questions and approve it.'
              : NO_PLANNER
          }
          onClick={() => {
            submit('plan');
          }}
        >
          Create and plan
        </Button>
        <Button
          variant={planDefault ? undefined : 'primary'}
          size="lg"
          className={planDefault ? undefined : 'font-semibold'}
          disabled={create.isPending}
          onClick={() => {
            submit('start');
          }}
        >
          Create and start
        </Button>
      </div>
    </form>
  );
}
