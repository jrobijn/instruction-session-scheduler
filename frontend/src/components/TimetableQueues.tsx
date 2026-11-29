import { useEffect, useState } from 'react';
import { api } from '../api';
import { useT } from '../i18n';
import { Alert, Card, Stack, Text, useToast } from '../ui';
import { GroupQueues, type GroupQueue, type GroupQueueEntry, type QueueTimeslot } from './GroupQueues';

interface TimetableQueuesData {
  timeslots: QueueTimeslot[];
  groups: GroupQueue[];
}

interface TimetableQueuesProps {
  timetableId: number;
  /** Changes when the timetable's groups change, so the queues are fetched again. */
  groupsKey: string;
}

/**
 * The queue of each of the timetable's groups as it stands today, for no session or weekday in
 * particular. Without a session it can't say who gets a spot: that depends on the session's
 * instructors.
 */
export function TimetableQueues({ timetableId, groupsKey }: TimetableQueuesProps) {
  const t = useT();
  const toast = useToast();
  const [data, setData] = useState<TimetableQueuesData | null>(null);
  const [error, setError] = useState('');

  const load = async () => {
    try {
      setData(await api.getTimetableQueues(timetableId));
      setError('');
    } catch (err: any) {
      setError(err.message);
    }
  };

  useEffect(() => { load(); }, [timetableId, groupsKey]);

  const toggleInviteNext = async (e: GroupQueueEntry) => {
    try {
      await api.setStudentInviteNext(e.id, !e.invite_next);
      load();
    } catch (err: any) {
      toast(err.message);
    }
  };

  return (
    <Card title={t.queuesTitle}>
      {error ? (
        <Alert tone="danger">{error}</Alert>
      ) : !data ? (
        <Text tone="muted">{t.loading}</Text>
      ) : (
        <Stack gap={4}>
          <Text as="p" tone="muted" size="sm">{t.timetableQueuesHint}</Text>
          <GroupQueues
            groups={data.groups}
            timeslots={data.timeslots}
            groupHint={g => t.timetableQueueGroupHint(g.percentage)}
            emptyHint={t.timetableQueueEmpty}
            tabCount={g => g.queue.length}
            statusLabel={t.queueAvailability}
            actions={(_, e) => [{ label: e.invite_next ? t.cancelInviteNext : t.inviteNext, onClick: () => toggleInviteNext(e) }]}
          />
        </Stack>
      )}
    </Card>
  );
}
