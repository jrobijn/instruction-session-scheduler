import { useEffect, useState } from 'react';
import { RefreshCw, Sparkles } from 'lucide-react';
import { api } from '../api';
import { useT } from '../i18n';
import { Alert, Badge, Button, Dialog, Row, Stack, Text, Tooltip } from '../ui';
import { GroupQueues, type GroupQueue, type GroupQueueEntry, type QueueTimeslot } from './GroupQueues';

/**
 * What generating the schedule would do with a student in the queue: invite them, or skip them
 * because none of the timeslots they allow had room.
 */
interface StudentSchedule {
  outcome: 'invited' | 'skipped';
  /** The start time they would be invited at; absent if skipped. */
  start_time?: string;
  /** Invited with a spot left over beyond the group quotas. */
  overflow: boolean;
}

interface SchedulePreview {
  /** The session's queues, as the timetable's queues list them. */
  timeslots: QueueTimeslot[];
  groups: GroupQueue[];
  /** What only the session can tell: what generating would do with those queues. */
  schedule: {
    total_slots: number;
    students_invited: number;
    /** Each group's quota of the spots, by group id. */
    slots: Record<number, number>;
    /** By student id; students in the queue who aren't listed don't get a spot. */
    students: Record<number, StudentSchedule>;
  };
}

interface SchedulePreviewDialogProps {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  sessionId: number;
  /** YYYY-MM-DD */
  sessionDate: string;
  /** The session already has a schedule, which generating would replace. */
  regenerate: boolean;
  generating: boolean;
  onGenerate: () => void;
}

/**
 * Each of the session's groups' queue for this session, and who generating the schedule would
 * invite from it. Computed by the server with the scheduler itself.
 */
export function SchedulePreviewDialog({ open, onOpenChange, sessionId, sessionDate, regenerate, generating, onGenerate }: SchedulePreviewDialogProps) {
  const t = useT();
  const [preview, setPreview] = useState<SchedulePreview | null>(null);
  const [error, setError] = useState('');

  // Fetched on every open: the preview is only valid for the state it was computed from.
  useEffect(() => {
    if (!open) return;
    let cancelled = false;
    setPreview(null);
    setError('');
    api.getSchedulePreview(sessionId)
      .then((p: SchedulePreview) => { if (!cancelled) setPreview(p); })
      .catch((err: Error) => { if (!cancelled) setError(err.message); });
    return () => { cancelled = true; };
  }, [open, sessionId]);

  const dayName = t.daysFull[new Date(sessionDate + 'T00:00:00').getDay()];

  const scheduled = (e: GroupQueueEntry): StudentSchedule | undefined => preview?.schedule.students[e.id];

  const sessionCell = (e: GroupQueueEntry) => {
    const s = scheduled(e);
    if (s?.outcome === 'skipped') {
      return (
        <Tooltip content={t.previewSkippedTooltip(e.preferred_timeslots?.join(', ') ?? '')}>
          <span><Badge tone="warning">{t.previewSkipped}</Badge></span>
        </Tooltip>
      );
    }

    if (s?.outcome !== 'invited') return null;

    const badge = <Badge tone="success">{t.previewInvited}</Badge>;
    return s.overflow ? <Tooltip content={t.previewOverflowTooltip}><span>{badge}</span></Tooltip> : badge;
  };

  return (
    <Dialog
      open={open}
      onOpenChange={onOpenChange}
      size="xl"
      title={t.schedulePreviewTitle}
      description={t.schedulePreviewHint(dayName)}
      footer={
        <>
          <Button onClick={() => onOpenChange(false)}>{t.close}</Button>
          <Button
            variant="primary"
            icon={regenerate ? <RefreshCw /> : <Sparkles />}
            onClick={onGenerate}
            disabled={generating || !preview}
          >
            {regenerate
              ? (generating ? t.regenerating : t.regenerateSchedule)
              : (generating ? t.generating : t.generateSchedule)}
          </Button>
        </>
      }
    >
      {error ? (
        <Alert tone="danger">{error}</Alert>
      ) : !preview ? (
        <Text tone="muted">{t.loading}</Text>
      ) : (
        <Stack gap={4}>
          {regenerate && <Alert tone="info">{t.regeneratePreviewHint}</Alert>}
          <Row gap={2}>
            <Badge mono icon={false}>{t.slotsCount(preview.schedule.total_slots)}</Badge>
            <Badge mono icon={false}>{t.previewInvitedCount(preview.schedule.students_invited)}</Badge>
          </Row>
          <GroupQueues
            groups={preview.groups}
            timeslots={preview.timeslots}
            dayName={dayName}
            groupHint={g => t.previewGroupHint(preview.schedule.slots[g.group_id] ?? 0)}
            emptyHint={t.previewNoOneInGroup(dayName)}
            tabCount={g => `${g.queue.filter(e => scheduled(e)?.outcome === 'invited').length}/${g.queue.length}`}
            assignedTime={e => scheduled(e)?.start_time}
            statusLabel={t.previewThisSession}
            statusCell={sessionCell}
          />
        </Stack>
      )}
    </Dialog>
  );
}
