import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Megaphone, Pencil, Plus, Trash2 } from "lucide-react";
import { useState } from "react";
import { api } from "../api/client";
import type { Announcement } from "../api/types";
import { Button, ErrorState, Field, Loading, Page, Panel } from "../components/ui";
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
  const feed = useQuery({
    queryKey: ["announcements", client],
    queryFn: ({ signal }) => api(client!).announcements(signal),
  });
  const save = useMutation({
    mutationFn: () => api(client!).saveAnnouncement(draft!),
    onSuccess: async () => {
      setDraft(null);
      await queryClient.invalidateQueries({ queryKey: ["announcements"] });
    },
  });
  const remove = useMutation({
    mutationFn: (id: number) => api(client!).deleteAnnouncement(id),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ["announcements"] }),
  });

  return (
    <Page title={t("announcements.title")} description={t("announcements.description")}>
      <Panel
        title={draft?.id ? t("announcements.edit") : t("announcements.compose")}
        titleHelp={t("announcements.ownSiteHint")}
        actions={
          draft ? (
            <Button variant="quiet" onClick={() => setDraft(null)}>
              {t("announcements.cancel")}
            </Button>
          ) : (
            <Button icon={<Plus size={15} />} onClick={() => setDraft({ ...EMPTY })}>
              {t("announcements.new")}
            </Button>
          )
        }
      >
        {draft ? (
          <form
            className="announcement-editor"
            onSubmit={(event) => {
              event.preventDefault();
              save.mutate();
            }}
          >
            <Field label={t("announcements.subject")} required>
              <input
                className="input"
                maxLength={120}
                required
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
            <Button type="submit" loading={save.isPending} disabled={!draft.title?.trim()}>
              {t("announcements.save")}
            </Button>
          </form>
        ) : null}
      </Panel>

      <Panel title={t("announcements.listTitle")}>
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
                  <Megaphone size={16} aria-hidden="true" />
                  <div>
                    <strong>{item.title}</strong>
                    <p>{item.body || t("announcements.noContent")}</p>
                  </div>
                </div>
                <div className="announcement-item-actions">
                  <span className="muted">
                    {item.enabled ? t("announcements.published") : t("announcements.unpublished")}
                    {item.pinned ? ` · ${t("announcements.pinned")}` : ""}
                  </span>
                  <Button
                    variant="quiet"
                    icon={<Pencil size={14} />}
                    aria-label={t("announcements.editItem")}
                    onClick={() => setDraft({ ...item })}
                  />
                  <Button
                    variant="quiet"
                    icon={<Trash2 size={14} />}
                    aria-label={t("announcements.deleteItem")}
                    onClick={() => {
                      if (window.confirm(t("announcements.confirmDelete"))) remove.mutate(item.id);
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
    </Page>
  );
}
