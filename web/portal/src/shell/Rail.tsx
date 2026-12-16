import type { Operator } from "../api";
import { Icon, Mark, type IconName } from "../Icons";
import { sectionHref, type CaseSection, type Route } from "../route";
import type { CaseInfo } from "../shellStore";
import { showText } from "../text";
import { Safe, IconButton } from "../ui";

interface Props {
  collapsed: boolean;
  route: Route;
  caseInfo: CaseInfo | null;
  operator: Operator | null | undefined;
  onToggle: () => void;
  onSignOut: () => void;
}

function Item({
  href,
  icon,
  label,
  count,
  attention,
  current,
  collapsed,
}: {
  href: string;
  icon: IconName;
  label: string;
  count?: number;
  attention?: number;
  current: boolean;
  collapsed: boolean;
}) {
  const extra = [count !== undefined ? `${count}` : "", attention ? `${attention} need attention` : ""].filter(Boolean).join(", ");
  const tip = collapsed ? `${label}${extra ? ` (${extra})` : ""}` : "";
  const spoken = collapsed ? `${label}${extra ? `, ${extra}` : ""}` : "";
  return (
    <li>
      <a href={href} className={current ? "rail-item current" : "rail-item"} aria-current={current ? "page" : undefined} title={showText(tip) || undefined} aria-label={showText(spoken) || undefined}>
        <Icon name={icon} />
        {!collapsed && <span className="rail-label">{label}</span>}
        {!collapsed && count !== undefined && <span className="rail-count mono">{count}</span>}
        {attention ? (
          <span className="rail-badge" role="img" aria-label={showText(`${attention} need attention`)} title={showText(`${attention} need attention`)}>
            {collapsed ? "" : attention}
          </span>
        ) : null}
      </a>
    </li>
  );
}

/** The left rail: 216 px, or 48 px with icons only. */
export function Rail({ collapsed, route, caseInfo, operator, onToggle, onSignOut }: Props) {
  const inCase = route.name === "case" && caseInfo !== null && caseInfo.id === route.id;
  const section: CaseSection = route.name === "case" ? (route.section ?? "workspace") : "workspace";
  return (
    <nav className="rail" aria-label="Main">
      <div className="rail-brand">
        <Mark />
        {!collapsed && <span className="brand-name">fartex</span>}
      </div>
      <div className="rail-scroll">
        <h2 className="rail-group">{collapsed ? "" : "Cases"}</h2>
        <ul>
          <Item href="#/" icon="list" label="Case list" current={route.name === "cases"} collapsed={collapsed} />
        </ul>
        {caseInfo && (
          <>
            <h2 className="rail-group" title={showText(collapsed ? caseInfo.ref : "") || undefined}>
              {collapsed ? "" : <Safe text={caseInfo.ref} max={30} />}
            </h2>
            <ul>
              <Item href={sectionHref(caseInfo.id, "workspace")} icon="workspace" label="Workspace" current={inCase && section === "workspace"} collapsed={collapsed} />
              <Item href={sectionHref(caseInfo.id, "evidence")} icon="evidence" label="Evidence" count={caseInfo.evidence} current={inCase && section === "evidence"} collapsed={collapsed} />
              <Item href={sectionHref(caseInfo.id, "findings")} icon="finding" label="Findings" count={caseInfo.findings} current={inCase && section === "findings"} collapsed={collapsed} />
              <Item
                href={sectionHref(caseInfo.id, "collections")}
                icon="collection"
                label="Collections"
                count={caseInfo.collections}
                attention={caseInfo.attention}
                current={inCase && section === "collections"}
                collapsed={collapsed}
              />
              <Item href={sectionHref(caseInfo.id, "briefs")} icon="file" label="Briefs" current={inCase && section === "briefs"} collapsed={collapsed} />
            </ul>
          </>
        )}
      </div>
      <div className="rail-foot">
        {operator && (
          <div className="rail-user" title={showText(operator.name)}>
            {!collapsed && (
              <span className="rail-who">
                <span className="muted small">Signed in as</span>
                <Safe text={operator.name} max={30} />
              </span>
            )}
            <IconButton icon="signout" label="Sign out" onClick={onSignOut} />
          </div>
        )}
        <IconButton icon={collapsed ? "chevronRight" : "chevronLeft"} label={collapsed ? "Widen the rail (Ctrl+B)" : "Narrow the rail (Ctrl+B)"} onClick={onToggle} />
      </div>
    </nav>
  );
}

