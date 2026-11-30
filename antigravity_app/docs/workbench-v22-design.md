# Vibe và Trợ lý — giao diện v22

Thiết kế lại vùng Vibe và Trợ lý trong TTG IDE, dùng cùng tông than, xám ấm và màu nhấn ngà. Backend Go, lịch sử, quyền chạy, model, RAG, Telegram và Dynamic tiếp tục dùng các luồng hiện có.

## Bố cục

- Thanh bên phân cấp rõ: nhận diện không gian, tạo hội thoại, tìm kiếm, lịch sử và các mục quản lý.
- Header thấp, hiển thị hội thoại hiện tại và nút thu/mở thanh bên.
- Vùng đọc khoảng 760 px, tin nhắn người dùng vừa nội dung; giảm những khối kéo dài ngang màn hình và khoảng cách dư.
- Composer của hai màn hình cùng nền, viền, độ cong và cỡ chữ. Điều khiển model và quyền vẫn nằm gần ô nhập.
- Trợ lý chuyển dải công cụ dài thành menu “Công cụ”, giữ các mục Web, Máy tính, IDE, Ảnh, Video, Âm thanh, Tệp, Lịch, Agent và thêm kết nối.
- Màn hình trống có gợi ý thao tác thật; bố cục có điều chỉnh cho cửa sổ hẹp và chế độ giảm chuyển động.

## Tham khảo

[Cursor Agent](https://cursor.com/help/ai-features/agent): hội thoại gắn với tác vụ và các điều khiển thực hiện, kiểm tra, dừng công việc.

[Claude Desktop](https://academy.claude.com/tutorials/navigating-the-claude-desktop-app): một điểm vào cho hội thoại, tài liệu, ứng dụng và kết nối. Bố cục TTG được thiết kế lại cho chức năng hiện có, không sao chép thương hiệu hoặc thêm chức năng giả.

## Kiểm tra

Đã chạy test Go toàn bộ và test frontend; TypeScript/Vite build production đã qua. Không thay dữ liệu lịch sử, model hoặc quyền của người dùng. Không thêm dependency.

Kiểm tra trực quan chưa hoàn tất: trình duyệt tích hợp bị tắt trong Work settings; các thao tác Chrome qua Computer Use không đưa được cửa sổ sang trang xem thử. Trang và dữ liệu mẫu đã được gỡ, máy chủ xem thử đã dừng. Không coi việc build thành công là bằng chứng giao diện đã được kiểm tra bằng mắt.
