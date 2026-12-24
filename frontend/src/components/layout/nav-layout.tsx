import { createContext, useCallback, useContext, useEffect, useState, type ReactNode } from 'react'

export type NavLayoutMode = 'topbar' | 'sidebar'

const LAYOUT_STORAGE_KEY = 'subseek-nav-layout'
const COLLAPSED_STORAGE_KEY = 'subseek-sidebar-collapsed'

interface NavLayoutContextValue {
  layout: NavLayoutMode
  collapsed: boolean
  setLayout: (mode: NavLayoutMode) => void
  toggleLayout: () => void
  setCollapsed: (val: boolean) => void
  toggleCollapsed: () => void
  taskDrawerOpen: boolean
  setTaskDrawerOpen: (open: boolean) => void
}

const NavLayoutContext = createContext<NavLayoutContextValue | null>(null)

function readInitialLayout(): NavLayoutMode {
  if (typeof window === 'undefined') return 'topbar'
  try {
    const raw = window.localStorage.getItem(LAYOUT_STORAGE_KEY)
    return raw === 'sidebar' ? 'sidebar' : 'topbar'
  } catch {
    return 'topbar'
  }
}

function readInitialCollapsed(): boolean {
  if (typeof window === 'undefined') return false
  try {
    return window.localStorage.getItem(COLLAPSED_STORAGE_KEY) === 'true'
  } catch {
    return false
  }
}

export function NavLayoutProvider({ children }: { children: ReactNode }) {
  const [layout, setLayoutState] = useState<NavLayoutMode>(readInitialLayout)
  const [collapsed, setCollapsedState] = useState<boolean>(readInitialCollapsed)
  const [taskDrawerOpen, setTaskDrawerOpen] = useState(false)

  useEffect(() => {
    try {
      window.localStorage.setItem(LAYOUT_STORAGE_KEY, layout)
    } catch {
      // ignore storage errors in restricted contexts
    }
    document.documentElement.dataset.navLayout = layout
  }, [layout])

  useEffect(() => {
    try {
      window.localStorage.setItem(COLLAPSED_STORAGE_KEY, String(collapsed))
    } catch {
      // ignore storage errors
    }
    document.documentElement.dataset.sidebarCollapsed = String(collapsed)
  }, [collapsed])

  const setLayout = useCallback((mode: NavLayoutMode) => {
    setLayoutState(mode)
  }, [])

  const toggleLayout = useCallback(() => {
    setLayoutState((prev) => (prev === 'topbar' ? 'sidebar' : 'topbar'))
  }, [])

  const setCollapsed = useCallback((val: boolean) => {
    setCollapsedState(val)
  }, [])

  const toggleCollapsed = useCallback(() => {
    setCollapsedState((prev) => !prev)
  }, [])

  return (
    <NavLayoutContext.Provider
      value={{
        layout,
        collapsed,
        setLayout,
        toggleLayout,
        setCollapsed,
        toggleCollapsed,
        taskDrawerOpen,
        setTaskDrawerOpen,
      }}
    >
      {children}
    </NavLayoutContext.Provider>
  )
}

export function useNavLayout(): NavLayoutContextValue {
  const ctx = useContext(NavLayoutContext)
  if (!ctx) {
    throw new Error('useNavLayout must be used inside NavLayoutProvider')
  }
  return ctx
}
