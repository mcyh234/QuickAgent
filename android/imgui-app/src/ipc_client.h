#pragma once

#include "brush_renderer.h"
#include <atomic>
#include <functional>
#include <string>
#include <thread>
#include <nlohmann/json.hpp>

class AgentIPC {
public:
    using UiActionFn = std::function<void(const std::string& action, const std::string& payload)>;

    AgentIPC() = default;
    ~AgentIPC();

    // Starts local TCP server on 127.0.0.1:18923 receiving NDJSON brush & UI events from quickagent-link.
    bool StartServer(BrushFBORenderer* brush, UiActionFn on_ui);
    void StopServer();

    // Minimal zero-dependency POSIX HTTP/1.1 JSON client targeting 127.0.0.1:18924.
    // If active_fd_out is provided, AbortFd(*active_fd_out) can interrupt an in-flight call immediately.
    static bool HttpJson(const std::string& method,
                         const std::string& path,
                         const std::string& body,
                         nlohmann::json& out,
                         std::string& err,
                         int timeout_sec = 10,
                         std::atomic<int>* active_fd_out = nullptr);

    // Binary HTTP/1.1 GET against 127.0.0.1:18924 (used by /local/fetch-image RGBA proxy).
    static bool HttpGetBinary(const std::string& path,
                              std::vector<uint8_t>& out,
                              std::string& err,
                              int timeout_sec = 12);

    static void AbortFd(std::atomic<int>& active_fd);

private:
    void AcceptLoop();
    void HandleClient(int fd);
    void DispatchLine(const std::string& line);

    std::atomic<bool> running_{false};
    int listen_fd_ = -1;
    std::thread accept_thread_;
    BrushFBORenderer* brush_ = nullptr;
    UiActionFn on_ui_;
};
