import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { AlertTriangle, Bell, Clock3, ChevronRight, Eye, Info, Megaphone, X } from "lucide-react";
import { api, type ApiClient } from "../api/client";
import { Button, Dialog, formatDate, IconButton } from "../components/ui";
import { useI18n } from "../i18n";
import { relativeTime } from "../lib/format";

/** 在控制台顶栏提供公告入口，个人端与管理端共用同一份网站公告。 */
export function OwnAnnouncements({ client }: { client: ApiClient | null }) {
  const { t } = useI18n();
  const [open, setOpen] = useState(false);
  const [selectedID, setSelectedID] = useState<number | null>(null);
  const feed = useQuery({
    queryKey: ["published-announcements"],
    queryFn: ({ signal }) => api(client!).publishedAnnouncements(signal),
    enabled: Boolean(client),
    // 公告可能由另一位管理员发布；定时拉取并在用户切回页面时立即更新。
    refetchInterval: 30_000,
    refetchOnWindowFocus: "always",
  });

  if (!client) return null;
  const selected = feed.data?.find((item) => item.id === selectedID);

  return (
    <>
      <div className="announcement-bell">
        <IconButton
          label={t("announcements.open")}
          onClick={() => {
            setSelectedID(null);
            setOpen(true);
          }}
        >
          <Bell size={17} />
        </IconButton>
        {feed.data?.length ? (
          <span className="announcement-bell-count" aria-hidden="true">
            {feed.data.length > 99 ? "99+" : feed.data.length}
          </span>
        ) : null}
      </div>
      {open ? (
        <Dialog
          title={
            selected ? (
              <div className="announcement-detail-heading">
                <span className="announcement-detail-kind">
                  <Info size={16} aria-hidden="true" />
                  <span>{t("announcements.label")}</span>
                </span>
                <strong>{selected.title}</strong>
                <span className="announcement-detail-meta">
                  <Clock3 size={14} aria-hidden="true" />
                  <time dateTime={selected.created_at}>
                    {relativeTime(selected.created_at, t)} · {formatDate(selected.created_at)}
                  </time>
                  <Eye size={14} aria-hidden="true" />
                  <span>{t("announcements.read")}</span>
                </span>
              </div>
            ) : (
              t("announcements.siteTitle")
            )
          }
          className={`own-announcements-dialog${selected ? " is-detail" : ""}`}
          closeAction={
            <IconButton
              label={t("common.close")}
              onClick={() => {
                if (selected) setSelectedID(null);
                else setOpen(false);
              }}
            >
              <X size={18} />
            </IconButton>
          }
          actions={
            selected ? (
              <div className="announcement-detail-footer">
                <span>
                  <Info size={14} aria-hidden="true" />
                  {t("announcements.readFooter")}
                </span>
                <Button variant="secondary" onClick={() => setSelectedID(null)}>
                  {t("common.close")}
                </Button>
              </div>
            ) : undefined
          }
          onClose={() => {
            if (selected) setSelectedID(null);
            else setOpen(false);
          }}
        >
          {selected ? (
            <article className="announcement-detail">
              {selected.body ? (
                <p className="announcement-detail-body">{selected.body}</p>
              ) : (
                <p className="announcement-detail-empty">{t("announcements.noContent")}</p>
              )}
            </article>
          ) : feed.isPending ? (
            <p className="announcement-feed-state" role="status">
              {t("announcements.loading")}
            </p>
          ) : feed.isError ? (
            <div className="announcement-feed-state">
              <p>{t("announcements.loadFailed")}</p>
              <Button variant="secondary" onClick={() => void feed.refetch()}>
                {t("common.retry")}
              </Button>
            </div>
          ) : feed.data?.length ? (
            <ul className="announcement-feed-list">
              {feed.data.map((item) => (
                <li key={item.id}>
                  <button
                    type="button"
                    className={`announcement-feed-item${item.tone === "warn" ? " is-warning" : ""}`}
                    onClick={() => setSelectedID(item.id)}
                  >
                    <span className="announcement-feed-icon" aria-hidden="true">
                      {item.tone === "warn" ? <AlertTriangle size={17} /> : <Megaphone size={17} />}
                    </span>
                    <span className="announcement-feed-copy">
                      <strong>{item.title}</strong>
                      <time dateTime={item.created_at}>{relativeTime(item.created_at, t)}</time>
                    </span>
                    {item.pinned ? (
                      <span className="announcement-feed-pinned">{t("announcements.pinned")}</span>
                    ) : null}
                    <ChevronRight
                      className="announcement-feed-chevron"
                      size={17}
                      aria-hidden="true"
                    />
                  </button>
                </li>
              ))}
            </ul>
          ) : (
            <div className="announcement-feed-empty">
              <span className="announcement-feed-empty-icon" aria-hidden="true">
                <Bell size={22} />
              </span>
              <p>{t("announcements.empty")}</p>
            </div>
          )}
        </Dialog>
      ) : null}
    </>
  );
}
