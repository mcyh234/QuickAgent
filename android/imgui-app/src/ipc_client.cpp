#include "ipc_client.h"

#include <arpa/inet.h>
#include <cstdio>
#include <cstdlib>
#include <cstring>
#include <netinet/in.h>
#include <poll.h>
#include <sstream>
#include <sys/socket.h>
#include <sys/time.h>
#include <unistd.h>

namespace {

void ParseHexColor(const std::string& hex, float& r, float& g, float& b) {
    r = 0.94f; g = 0.27f; b = 0.27f;
    std::string s = hex;
    if (!s.empty() && s[0] == '#') s.erase(0, 1);
    if (s.size() == 6) {
        unsigned int val = 0;
        if (sscanf(s.c_str(), "%x", &val) == 1) {
            r = ((val >> 16) & 0xFF) / 255.0f;
            g = ((val >> 8) & 0xFF) / 255.0f;
            b = (val & 0xFF) / 255.0f;
        }
    }
}

std::vector<BrushPt> ParsePoints(const nlohmann::json& j) {
    std::vector<BrushPt> pts;
    if (!j.is_array()) return pts;
    pts.reserve(j.size());
    for (const auto& p : j) {
        if (!p.is_object()) continue;
        float x = p.value("x", -1.0f);
        float y = p.value("y", -1.0f);
        if (x >= 0.0f && x <= 1.0f && y >= 0.0f && y <= 1.0f) {
            pts.push_back({x, y});
        }
    }
    return pts;
}

} // namespace

AgentIPC::~AgentIPC() {
    StopServer();
}

bool AgentIPC::StartServer(BrushFBORenderer* brush, UiActionFn on_ui) {
    brush_ = brush;
    on_ui_ = std::move(on_ui);

    listen_fd_ = socket(AF_INET, SOCK_STREAM, 0);
    if (listen_fd_ < 0) return false;

    int opt = 1;
    setsockopt(listen_fd_, SOL_SOCKET, SO_REUSEADDR, &opt, sizeof(opt));

    sockaddr_in addr{};
    addr.sin_family = AF_INET;
    addr.sin_port = htons(18923);
    addr.sin_addr.s_addr = htonl(INADDR_LOOPBACK);

    if (bind(listen_fd_, reinterpret_cast<sockaddr*>(&addr), sizeof(addr)) < 0) {
        fprintf(stderr, "[ipc] bind 127.0.0.1:18923 failed\n");
        close(listen_fd_);
        listen_fd_ = -1;
        return false;
    }
    if (listen(listen_fd_, 16) < 0) {
        close(listen_fd_);
        listen_fd_ = -1;
        return false;
    }

    running_.store(true);
    accept_thread_ = std::thread(&AgentIPC::AcceptLoop, this);
    fprintf(stderr, "[ipc] listening on 127.0.0.1:18923 for brush & UI events\n");
    return true;
}

void AgentIPC::StopServer() {
    running_.store(false);
    if (listen_fd_ >= 0) {
        shutdown(listen_fd_, SHUT_RDWR);
        close(listen_fd_);
        listen_fd_ = -1;
    }
    if (accept_thread_.joinable()) {
        accept_thread_.join();
    }
}

void AgentIPC::AcceptLoop() {
    while (running_.load()) {
        int lfd = listen_fd_;
        if (lfd < 0) break;
        struct pollfd pfd{lfd, POLLIN, 0};
        int ret = poll(&pfd, 1, 100);
        if (ret <= 0) continue;
        if (!running_.load()) break;
        sockaddr_in cli{};
        socklen_t len = sizeof(cli);
        int fd = accept(lfd, reinterpret_cast<sockaddr*>(&cli), &len);
        if (fd < 0) {
            if (!running_.load()) break;
            continue;
        }
        std::thread(&AgentIPC::HandleClient, this, fd).detach();
    }
}

void AgentIPC::HandleClient(int fd) {
    std::string buf;
    char tmp[4096];
    while (running_.load()) {
        ssize_t n = recv(fd, tmp, sizeof(tmp), 0);
        if (n <= 0) break;
        buf.append(tmp, (size_t)n);
        size_t pos = 0;
        while ((pos = buf.find('\n')) != std::string::npos) {
            std::string line = buf.substr(0, pos);
            buf.erase(0, pos + 1);
            if (!line.empty() && line.back() == '\r') line.pop_back();
            if (!line.empty()) DispatchLine(line);
        }
    }
    close(fd);
}

void AgentIPC::DispatchLine(const std::string& line) {
    try {
        auto j = nlohmann::json::parse(line);
        std::string kind = j.value("kind", "");
        if (kind == "brush" && brush_) {
            const auto& ev = j.contains("event") ? j["event"] : j;
            std::string type = ev.value("type", "");
            if (type == "clear") {
                brush_->Clear();
            } else if (type == "undo") {
                brush_->Undo();
            } else if (type == "start") {
                float r, g, b;
                ParseHexColor(ev.value("color", "#ef4444"), r, g, b);
                brush_->StartStroke(
                    ev.value("stroke_id", ""),
                    r, g, b,
                    ev.value("width", 0.008f),
                    ev.value("eraser", false),
                    ParsePoints(ev.contains("points") ? ev["points"] : nlohmann::json::array())
                );
            } else if (type == "move" || type == "end") {
                brush_->AppendPoints(
                    ev.value("stroke_id", ""),
                    ParsePoints(ev.contains("points") ? ev["points"] : nlohmann::json::array())
                );
            } else if (type == "sync_all" && ev.contains("strokes") && ev["strokes"].is_array()) {
                std::vector<BrushStrokeData> all;
                for (const auto& s : ev["strokes"]) {
                    BrushStrokeData item;
                    item.id = s.value("id", "");
                    ParseHexColor(s.value("color", "#ef4444"), item.r, item.g, item.b);
                    item.norm_width = s.value("width", 0.008f);
                    item.eraser = s.value("eraser", false);
                    item.points = ParsePoints(s.contains("points") ? s["points"] : nlohmann::json::array());
                    if (!item.points.empty()) all.push_back(std::move(item));
                }
                brush_->ReplaceAll(std::move(all));
            }
        } else if (kind == "ui" && on_ui_) {
            on_ui_(j.value("action", ""), j.value("payload", ""));
        }
    } catch (...) {
    }
}

void AgentIPC::AbortFd(std::atomic<int>& active_fd) {
    int fd = active_fd.exchange(-1);
    if (fd >= 0) {
        shutdown(fd, SHUT_RDWR);
    }
}

bool AgentIPC::HttpJson(const std::string& method,
                        const std::string& path,
                        const std::string& body,
                        nlohmann::json& out,
                        std::string& err,
                        int timeout_sec,
                        std::atomic<int>* active_fd_out) {
    int fd = socket(AF_INET, SOCK_STREAM, 0);
    if (fd < 0) {
        err = "socket failed";
        return false;
    }
    if (active_fd_out) active_fd_out->store(fd);
    auto clearFd = [&]() {
        if (active_fd_out) {
            int expected = fd;
            active_fd_out->compare_exchange_strong(expected, -1);
        }
        close(fd);
    };

    struct timeval tv{};
    tv.tv_sec = timeout_sec;
    tv.tv_usec = 0;
    setsockopt(fd, SOL_SOCKET, SO_RCVTIMEO, &tv, sizeof(tv));
    setsockopt(fd, SOL_SOCKET, SO_SNDTIMEO, &tv, sizeof(tv));

    sockaddr_in addr{};
    addr.sin_family = AF_INET;
    addr.sin_port = htons(18924);
    addr.sin_addr.s_addr = htonl(INADDR_LOOPBACK);

    if (connect(fd, reinterpret_cast<sockaddr*>(&addr), sizeof(addr)) < 0) {
        clearFd();
        err = "无法连接本地协同守护 (127.0.0.1:18924)";
        return false;
    }

    std::ostringstream req;
    req << method << " " << path << " HTTP/1.1\r\n"
        << "Host: 127.0.0.1:18924\r\n"
        << "Connection: close\r\n"
        << "Accept: application/json\r\n";
    if (!body.empty() || method == "POST" || method == "PUT") {
        req << "Content-Type: application/json\r\n"
            << "Content-Length: " << body.size() << "\r\n";
    }
    req << "\r\n" << body;
    std::string reqStr = req.str();

    size_t sent = 0;
    while (sent < reqStr.size()) {
        ssize_t n = send(fd, reqStr.data() + sent, reqStr.size() - sent, 0);
        if (n <= 0) {
            clearFd();
            err = "HTTP 发送失败或已取消";
            return false;
        }
        sent += (size_t)n;
    }

    std::string resp;
    char buf[4096];
    while (true) {
        ssize_t n = recv(fd, buf, sizeof(buf), 0);
        if (n <= 0) break;
        resp.append(buf, (size_t)n);
        if (resp.size() > 8 * 1024 * 1024) break;
    }
    clearFd();

    size_t hdrEnd = resp.find("\r\n\r\n");
    if (hdrEnd == std::string::npos) {
        err = "HTTP 响应格式错误";
        return false;
    }
    std::string payload = resp.substr(hdrEnd + 4);
    // Handle chunked transfer encoding if present
    if (resp.substr(0, hdrEnd).find("Transfer-Encoding: chunked") != std::string::npos ||
        resp.substr(0, hdrEnd).find("transfer-encoding: chunked") != std::string::npos) {
        std::string decoded;
        size_t pos = 0;
        while (pos < payload.size()) {
            size_t crlf = payload.find("\r\n", pos);
            if (crlf == std::string::npos) break;
            size_t chunkLen = strtoul(payload.substr(pos, crlf - pos).c_str(), nullptr, 16);
            if (chunkLen == 0) break;
            pos = crlf + 2;
            if (pos + chunkLen > payload.size()) break;
            decoded.append(payload, pos, chunkLen);
            pos += chunkLen + 2;
        }
        payload = std::move(decoded);
    }

    try {
        out = nlohmann::json::parse(payload);
        return true;
    } catch (const std::exception& ex) {
        err = std::string("JSON 解析失败: ") + ex.what();
        return false;
    }
}

bool AgentIPC::HttpGetBinary(const std::string& path,
                             std::vector<uint8_t>& out,
                             std::string& err,
                             int timeout_sec) {
    out.clear();
    int fd = socket(AF_INET, SOCK_STREAM, 0);
    if (fd < 0) {
        err = "socket failed";
        return false;
    }
    struct timeval tv{};
    tv.tv_sec = timeout_sec;
    tv.tv_usec = 0;
    setsockopt(fd, SOL_SOCKET, SO_RCVTIMEO, &tv, sizeof(tv));
    setsockopt(fd, SOL_SOCKET, SO_SNDTIMEO, &tv, sizeof(tv));

    sockaddr_in addr{};
    addr.sin_family = AF_INET;
    addr.sin_port = htons(18924);
    addr.sin_addr.s_addr = htonl(INADDR_LOOPBACK);

    if (connect(fd, reinterpret_cast<sockaddr*>(&addr), sizeof(addr)) < 0) {
        close(fd);
        err = "connect failed";
        return false;
    }

    std::ostringstream req;
    req << "GET " << path << " HTTP/1.1\r\n"
        << "Host: 127.0.0.1:18924\r\n"
        << "Connection: close\r\n\r\n";
    std::string reqStr = req.str();
    size_t sent = 0;
    while (sent < reqStr.size()) {
        ssize_t n = send(fd, reqStr.data() + sent, reqStr.size() - sent, 0);
        if (n <= 0) {
            close(fd);
            err = "send failed";
            return false;
        }
        sent += (size_t)n;
    }

    std::string raw;
    char buf[8192];
    while (true) {
        ssize_t n = recv(fd, buf, sizeof(buf), 0);
        if (n <= 0) break;
        raw.append(buf, (size_t)n);
        if (raw.size() > 16 * 1024 * 1024) break;
    }
    close(fd);

    size_t hdrEnd = raw.find("\r\n\r\n");
    if (hdrEnd == std::string::npos) {
        err = "bad response";
        return false;
    }
    std::string statusLine = raw.substr(0, raw.find("\r\n"));
    if (statusLine.find(" 200 ") == std::string::npos) {
        err = statusLine;
        return false;
    }
    size_t bodyStart = hdrEnd + 4;
    if (bodyStart >= raw.size()) {
        err = "empty body";
        return false;
    }
    out.assign(raw.begin() + bodyStart, raw.end());
    return true;
}
