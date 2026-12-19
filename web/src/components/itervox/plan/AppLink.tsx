import type { ReactNode } from 'react';
import { Link, useInRouterContext } from 'react-router';
import { routerBasename } from '../../../auth/apiBase';

/**
 * A link to a dashboard page (`to` is the path below the router basename,
 * like `/repo#hotspots`). The plan view renders both inside the dashboard's
 * router (the issue detail's Plan tab) and outside it (the companion page,
 * which App renders before the router): there a router Link cannot work,
 * so it is a plain link under the basename (the hub's project prefix).
 */
export function AppLink({
  to,
  className,
  title,
  children,
}: {
  to: string;
  className?: string;
  title?: string;
  children: ReactNode;
}) {
  const inRouter = useInRouterContext();
  if (inRouter) {
    return (
      <Link to={to} className={className} title={title}>
        {children}
      </Link>
    );
  }
  return (
    <a href={`${routerBasename()}${to}`} className={className} title={title}>
      {children}
    </a>
  );
}
