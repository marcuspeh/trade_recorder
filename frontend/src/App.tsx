import type { ReactElement } from "react";
import { createBrowserRouter, RouterProvider } from "react-router-dom";
import { Layout } from "./components/Layout";
import { OverviewPage } from "./pages/OverviewPage";
import { TrackerDetailPage } from "./pages/TrackerDetailPage";

const router = createBrowserRouter([
  {
    path: "/",
    element: <Layout />,
    children: [
      { index: true, element: <OverviewPage /> },
      { path: "trackers/:id", element: <TrackerDetailPage /> },
      { path: "*", element: <OverviewPage /> },
    ],
  },
]);

export function App(): ReactElement {
  return <RouterProvider router={router} />;
}
