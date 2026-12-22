import { useMemo, useState } from 'react';
import { ApiError } from '../../../auth/apiRequest';
import { UnauthorizedError } from '../../../auth/UnauthorizedError';
import { PLAN_CAPABILITY } from '../../../queries/plan';
import { usePlaybooks } from '../../../queries/playbooks';
import { useCreateTask, useTaskTemplates } from '../../../queries/tasks';
import { useItervoxStore } from '../../../store/itervoxStore';
import { useToastStore } from '../../../store/toastStore';
import type { TaskTemplate } from '../../../types/schemas';
import { EMPTY_PROFILES } from '../../../utils/constants';
import { openIssuePlan } from '../../../utils/openIssuePlan';
import { Button } from '../../ui/button';
import { Input } from '../../ui/Input';
import { Select } from '../../ui/Select';
import { Textarea } from '../../ui/Textarea';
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

/**
 * #251 — the New task form: a title, custom instructions (Markdown), where
 * the task lives, and optionally a profile, backend, playbook and base
 * branch. A saved template pre-fills it; its `{{var}}` placeholders get an
 * input each. "Create" leaves the task in the first active state;
 * "Create and start" asks the daemon to dispatch it now (slots, guardrails,
 * budgets and dependencies still apply). "Create and plan" (a daemon that
 * drafts plans and has a backlog state) has the daemon create it in the
 * first backlog state, where dispatch leaves it alone, and start its plan in
 * the same request; the issue opens on its Plan tab, and approving the plan
 * moves it to an active state.
 */

/** What a submit does after creating the task. */
type After = 'create' | 'start' | 'plan';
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
  // Planning first holds the task in a backlog state, so it needs one.
  const plans = useItervoxStore(
    (s) =>
      (s.snapshot?.capabilities?.includes(PLAN_CAPABILITY) ?? false) &&
      (s.snapshot?.backlogStates?.length ?? 0) > 0,
  );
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
  const submit = (after: After) => {
    const { request, errors: found } = buildTaskRequest(draft, vars, after === 'start', localTasks);
    setErrors(found);
    if (!request) return;
    create.mutate(after === 'plan' ? { ...request, plan: true } : request, {
      onSuccess: (res) => {
        setDraft(EMPTY_DRAFT);
        setVars({});
        onDone();
        if (after !== 'plan') return;
        // The task exists either way; a refused draft is a toast, and the
        // Plan tab still offers Draft plan.
        openIssuePlan(res.identifier);
        if (res.planError) {
          useToastStore.getState().addToast(`Plan not drafted: ${res.planError}`, 'error');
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
        error={errors.instructions}
        hint="Markdown. Added to this task's prompt after the playbook; editable until it starts."
      >
        <Textarea
          rows={6}
          value={draft.instructions}
          invalid={Boolean(errors.instructions)}
          onChange={(e) => {
            patch({ instructions: e.target.value });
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
      <div className="flex justify-end gap-2">
        <Button type="submit" size="lg" disabled={create.isPending}>
          Create
        </Button>
        {plans && (
          <Button
            size="lg"
            disabled={create.isPending}
            title="Hold the task in the backlog, draft its plan and open it; approving the plan starts it"
            onClick={() => {
              submit('plan');
            }}
          >
            Create and plan
          </Button>
        )}
        <Button
          variant="primary"
          size="lg"
          className="font-semibold"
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
