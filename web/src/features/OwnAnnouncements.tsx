import { useQuery } from "@tanstack/react-query";
import { Megaphone } from "lucide-react";
import { api } from "../api/client";
import { Panel } from "../components/ui";
import { useI18n } from "../i18n";
import { useSession } from "../session";

/** 在总览展示网关管理员发布的公告，与上游站点公告保持独立。 */
export function OwnAnnouncements() {
  const { client } = useSession();
  const { t } = useI18n();
  const feed = useQuery({
    queryKey: ["published-announcements"],
    queryFn: ({ signal }) => api(client!).publishedAnnouncements(signal),
    staleTime: 60_000,
  });
  if (feed.isError || !feed.data?.length) return null;
  return (
    <Panel title={t("announcements.siteTitle")} className="own-announcement-panel">
      <div className="own-announcement-list">
        {feed.data.map((item) => (
          <article
            className={`own-announcement${item.tone === "warn" ? " is-warning" : ""}`}
            key={item.id}
          >
            <Megaphone size={16} aria-hidden="true" />
            <div>
              <strong>{item.title}</strong>
              {item.body ? <p>{item.body}</p> : null}
            </div>
          </article>
        ))}
      </div>
    </Panel>
  );
}
