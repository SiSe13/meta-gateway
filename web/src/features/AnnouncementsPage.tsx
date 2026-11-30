import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Megaphone, Pencil, Plus, Trash2 } from "lucide-react";
import { useState } from "react";
import { api } from "../api/client";
import type { Announcement } from "../api/types";
import {
  Button,
  ConfirmDialog,
  Dialog,
  ErrorState,
  Field,
  Loading,
  Page,
  Panel,
} from "../components/ui";
import { useI18n } from "../i18n";
import { useSession } from "../session";

const EMPTY: Partial<Announcement> = {
  title: "",
  body: "",
  tone: "info",
  pinned: false,
  enabled: true,
};

/** 让管理员创建、编辑、置顶或下架网关自己的公告。 */
export function AnnouncementsPage() {
  const { client } = useSession();
  const { t } = useI18n();
  const queryClient = useQueryClient();
  const [draft, setDraft] = useState<Partial<Announcement> | null>(null);
  const [deleteTarget, setDeleteTarget] = useState<number | null>(null);
  const feed = useQuery({
    queryKey: ["announcements", client],
    queryFn: ({ signal }) => api(client!).announcements(signal),
  });
  const save = useMutation({
    mutationFn: () => api(client!).saveAnnouncement(draft!),
    onSuccess: async () => {
      setDraft(null);
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ["announcements"] }),
        queryClient.invalidateQueries({ queryKey: ["published-announcements"] }),
      ]);
    },
  });
  const remove = useMutation({
    mutationFn: (id: number) => api(client!).deleteAnnouncement(id),
    onSuccess: async () => {
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ["announcements"] }),
        queryClient.invalidateQueries({ queryKey: ["published-announcements"] }),
      ]);
      setDeleteTarget(null);
    },
  });
  const openDraft = (next: Partial<Announcement>) => {
    save.reset();
    setDraft(next);
  };
  const closeDraft = () => {
    if (!save.isPending) setDraft(null);
  };
  const formID = "announcement-editor-form";

  return (
    <Page title={t("announcements.title")} hideHeading className="announcements-page">
      <Panel
        title={t("announcements.listTitle")}
        titleHelp={t("announcements.ownSiteHint")}
        className="announcements-panel"
        actions={
          <Button icon={<Plus size={15} />} onClick={() => openDraft({ ...EMPTY })}>
            {t("announcements.new")}
          </Button>
        }
      >
        {feed.isPending ? (
          <Loading />
        ) : feed.isError ? (
          <ErrorState error={feed.error} retry={() => void feed.refetch()} />
        ) : feed.data?.length ? (
          <div className="announcement-list">
            {feed.data.map((item) => (
              <article
                className={`announcement-item${item.tone === "warn" ? " is-warning" : ""}`}
                key={item.id}
              >
                <div className="announcement-item-main">
                  <span className="announcement-icon" aria-hidden="true">
                    <Megaphone size={17} />
                  </span>
                  <div className="announcement-item-copy">
                    <strong>{item.title}</strong>
                    <p>{item.body || t("announcements.noContent")}</p>
                  </div>
                </div>
                <div className="announcement-item-actions">
                  <span className={`announcement-status${item.enabled ? " is-published" : ""}`}>
                    {item.enabled ? t("announcements.published") : t("announcements.unpublished")}
                  </span>
                  {item.pinned ? (
                    <span className="announcement-pin">{t("announcements.pinned")}</span>
                  ) : null}
                  <Button
                    variant="quiet"
                    className="announcement-action-edit"
                    icon={<Pencil size={14} />}
                    aria-label={t("announcements.editItem")}
                    onClick={() => openDraft({ ...item })}
                  />
                  <Button
                    variant="quiet"
                    className="announcement-action-delete"
                    icon={<Trash2 size={14} />}
                    aria-label={t("announcements.deleteItem")}
                    onClick={() => {
                      remove.reset();
                      setDeleteTarget(item.id);
                    }}
                  />
                </div>
              </article>
            ))}
          </div>
        ) : (
          <p className="muted">{t("announcements.empty")}</p>
        )}
      </Panel>
      {draft ? (
        <Dialog
          title={draft.id ? t("announcements.edit") : t("announcements.compose")}
          onClose={closeDraft}
          busy={save.isPending}
          className="announcement-dialog"
          actions={
            <>
              <Button variant="secondary" onClick={closeDraft}>
                {t("announcements.cancel")}
              </Button>
              <Button
                type="submit"
                form={formID}
                loading={save.isPending}
                disabled={!draft.title?.trim()}
              >
                {t("announcements.save")}
              </Button>
            </>
          }
        >
          <form
            id={formID}
            className="announcement-editor"
            onSubmit={(event) => {
              event.preventDefault();
              if (!save.isPending && draft.title?.trim()) save.mutate();
            }}
          >
            <Field label={t("announcements.subject")} required>
              <input
                className="input"
                maxLength={120}
                required
                autoFocus
                value={draft.title ?? ""}
                onChange={(event) => setDraft({ ...draft, title: event.target.value })}
              />
            </Field>
            <Field label={t("announcements.content")} hint={t("announcements.contentHint")}>
              <textarea
                className="input announcement-body"
                maxLength={4000}
                value={draft.body ?? ""}
                onChange={(event) => setDraft({ ...draft, body: event.target.value })}
              />
            </Field>
            <div className="announcement-options">
              <label>
                <input
                  type="checkbox"
                  checked={draft.tone === "warn"}
                  onChange={(event) =>
                    setDraft({ ...draft, tone: event.target.checked ? "warn" : "info" })
                  }
                />{" "}
                {t("announcements.warning")}
              </label>
              <label>
                <input
                  type="checkbox"
                  checked={Boolean(draft.pinned)}
                  onChange={(event) => setDraft({ ...draft, pinned: event.target.checked })}
                />{" "}
                {t("announcements.pinned")}
              </label>
              <label>
                <input
                  type="checkbox"
                  checked={draft.enabled !== false}
                  onChange={(event) => setDraft({ ...draft, enabled: event.target.checked })}
                />{" "}
                {t("announcements.published")}
              </label>
            </div>
            {save.isError ? <p className="field-error">{String(save.error)}</p> : null}
          </form>
        </Dialog>
      ) : null}
      {deleteTarget !== null ? (
        <ConfirmDialog
          title={t("announcements.deleteItem")}
          message={t("announcements.confirmDelete")}
          pending={remove.isPending}
          error={remove.error}
          onConfirm={() => remove.mutate(deleteTarget)}
          onClose={() => {
            if (!remove.isPending) setDeleteTarget(null);
          }}
        />
      ) : null}
    </Page>
  );
}
