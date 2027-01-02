import { BrowserRouter, Navigate, Route, Routes } from "react-router";

import { RequireAuth } from "../auth/RequireAuth";
import { AppLayout } from "../layouts/AppLayout";
import { BillingPage } from "../pages/BillingPage";
import { LoginPage } from "../pages/LoginPage";
import { ProjectsPage } from "../pages/ProjectsPage";
import { SessionsPage } from "../pages/SessionsPage";
import { generatedResourceRoutes } from "../resources";

export function AppRouter() {
  return (
    <BrowserRouter>
      <Routes>
        <Route path="login" element={<LoginPage />} />
        <Route element={<RequireAuth />}>
          <Route element={<AppLayout />}>
            <Route index element={<ProjectsPage />} />
            <Route path="billing" element={<BillingPage />} />
            <Route path="sessions" element={<SessionsPage />} />
            {generatedResourceRoutes.map((route) => (
              <Route key={String(route.path)} path={route.path} element={route.element} />
            ))}
            <Route path="*" element={<Navigate to="/" replace />} />
          </Route>
        </Route>
      </Routes>
    </BrowserRouter>
  );
}
