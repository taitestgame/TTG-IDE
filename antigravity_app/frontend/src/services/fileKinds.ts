// ============================================================================
// TỆP: frontend/src/services/fileKinds.ts
// MỤC ĐÍCH: Tiện ích nhận biết tệp nhị phân theo phần mở rộng (isBinaryFile).
// LIÊN KẾT: Được App.tsx, IDEMode.tsx, StatusBar.tsx, TitleBar.tsx gọi.
// ============================================================================

// [isBinaryFile] Tác dụng: Component/Hàm giao diện xử lý is binary tệp tin | Liên kết: frontend/src/services/fileKinds.ts.
export const isBinaryFile = (path: string): boolean => /\.(?:pyc|pyo|exe|dll|so|dylib|bin|png|jpe?g|gif|webp|ico|pdf|zip|7z|gz|woff2?|ttf|mp[34]|wav|sqlite3?|db)$/i.test(path);
