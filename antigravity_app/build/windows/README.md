# TTG IDE – Ứng dụng hỗ trợ Vibe Coding

## Bản cài Windows

Bản cài gồm tệp thực thi, NodeRuntime và LanguageServers. Gói cài ngoại tuyến kèm WebView2 Runtime cạnh chương trình. Giải nén toàn bộ, mở Install-TTG-IDE.cmd rồi chọn thư mục trống. Bộ cài đặt theo tài khoản hiện tại và tạo lối tắt Start Menu.

## Workspace và dữ liệu

TTG_ASSISTANT_WORKSPACE hoặc workspace đã lưu được dùng khi đường dẫn hợp lệ và có thể ghi. Lần đầu khởi động dùng thư mục Workspace thuộc thư mục dữ liệu ứng dụng của tài khoản. Nhờ đó IDE có thể tách dữ liệu dự án khỏi thư mục cài, kể cả khi chương trình được khởi chạy từ WindowsApps. Người dùng vẫn có thể mở workspace khác bằng giao diện.

## Logo và build

Tệp nguồn biểu tượng nằm tại build/appicon.png và build/windows/icon.ico. Tệp tài nguyên Windows amd64 được tạo bằng rsrc v0.10.2. Khi tạo lại, thay các biến mẫu trong build/windows/wails.exe.manifest bằng tên và phiên bản thật trước khi đưa manifest vào rsrc. Chạy npm ci và npm run build trong frontend, sau đó chạy go build -tags desktop,production -ldflags "-H windowsgui" từ mô-đun Go.

## Kiểm thử

Chạy go test -p 1 -count=1 ./... và go vet ./... ở thư mục mô-đun. Chạy npm test và npm run design:check trong frontend. Các phép thử tích hợp model dùng cấu hình cục bộ và dữ liệu thử cô lập. Nhập khóa qua Cài đặt hoặc kênh cấu hình cục bộ của hệ thống.
