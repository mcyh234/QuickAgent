#include "rich_renderer.h"
#include "ipc_client.h"

#include <algorithm>
#include <cctype>
#include <cmath>
#include <cstdio>
#include <cstring>
#include <sstream>
#include <thread>

namespace {

std::string UrlEncode(const std::string& s) {
    static const char* hex = "0123456789ABCDEF";
    std::string out;
    out.reserve(s.size() * 2);
    for (unsigned char c : s) {
        if ((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
            c == '-' || c == '_' || c == '.' || c == '~') {
            out.push_back((char)c);
        } else {
            out.push_back('%');
            out.push_back(hex[(c >> 4) & 0xF]);
            out.push_back(hex[c & 0xF]);
        }
    }
    return out;
}

std::string Trim(const std::string& s) {
    size_t a = 0;
    while (a < s.size() && (s[a] == ' ' || s[a] == '\t' || s[a] == '\r' || s[a] == '\n')) ++a;
    size_t b = s.size();
    while (b > a && (s[b - 1] == ' ' || s[b - 1] == '\t' || s[b - 1] == '\r' || s[b - 1] == '\n')) --b;
    return s.substr(a, b - a);
}

void ReplaceAll(std::string& s, const std::string& from, const std::string& to) {
    if (from.empty()) return;
    size_t pos = 0;
    while ((pos = s.find(from, pos)) != std::string::npos) {
        s.replace(pos, from.size(), to);
        pos += to.size();
    }
}

// Extracts balanced `{...}` starting at pos (pointing to '{'). Returns inner content and advances pos past '}'.
bool ExtractBraced(const std::string& s, size_t& pos, std::string& inner) {
    while (pos < s.size() && s[pos] == ' ') ++pos;
    if (pos >= s.size() || s[pos] != '{') return false;
    int depth = 0;
    size_t start = pos + 1;
    for (size_t i = pos; i < s.size(); ++i) {
        if (s[i] == '{') ++depth;
        else if (s[i] == '}') {
            --depth;
            if (depth == 0) {
                inner = s.substr(start, i - start);
                pos = i + 1;
                return true;
            }
        }
    }
    return false;
}

std::string ToSuperscript(const std::string& raw) {
    std::string out;
    for (char c : raw) {
        switch (c) {
            case '0': out += "⁰"; break;
            case '1': out += "¹"; break;
            case '2': out += "²"; break;
            case '3': out += "³"; break;
            case '4': out += "⁴"; break;
            case '5': out += "⁵"; break;
            case '6': out += "⁶"; break;
            case '7': out += "⁷"; break;
            case '8': out += "⁸"; break;
            case '9': out += "⁹"; break;
            case '+': out += "⁺"; break;
            case '-': out += "⁻"; break;
            case '=': out += "⁼"; break;
            case '(': out += "⁽"; break;
            case ')': out += "⁾"; break;
            case 'n': out += "ⁿ"; break;
            case 'i': out += "ⁱ"; break;
            default: return "^(" + raw + ")";
        }
    }
    return out;
}

std::string ToSubscript(const std::string& raw) {
    std::string out;
    for (char c : raw) {
        switch (c) {
            case '0': out += "₀"; break;
            case '1': out += "₁"; break;
            case '2': out += "₂"; break;
            case '3': out += "₃"; break;
            case '4': out += "₄"; break;
            case '5': out += "₅"; break;
            case '6': out += "₆"; break;
            case '7': out += "₇"; break;
            case '8': out += "₈"; break;
            case '9': out += "₉"; break;
            case '+': out += "₊"; break;
            case '-': out += "₋"; break;
            case '=': out += "₌"; break;
            case '(': out += "₍"; break;
            case ')': out += "₎"; break;
            default: return "_" + raw;
        }
    }
    return out;
}

ImU32 Col32(const ImVec4& v, float a_mul = 1.0f) {
    return IM_COL32(
        (int)(std::clamp(v.x, 0.0f, 1.0f) * 255.0f),
        (int)(std::clamp(v.y, 0.0f, 1.0f) * 255.0f),
        (int)(std::clamp(v.z, 0.0f, 1.0f) * 255.0f),
        (int)(std::clamp(v.w * a_mul, 0.0f, 1.0f) * 255.0f)
    );
}

bool IsLikelyImageURL(const std::string& u) {
    if (u.rfind("http://", 0) != 0 && u.rfind("https://", 0) != 0) return false;
    std::string low = u;
    for (char& c : low) c = (char)std::tolower((unsigned char)c);
    size_t q = low.find('?');
    if (q != std::string::npos) low = low.substr(0, q);
    auto endsWith = [&](const char* ext) {
        size_t el = std::strlen(ext);
        return low.size() >= el && low.compare(low.size() - el, el, ext) == 0;
    };
    return endsWith(".png") || endsWith(".jpg") || endsWith(".jpeg") || endsWith(".gif") || endsWith(".webp");
}

struct MatrixData {
    std::string env; // pmatrix, bmatrix, vmatrix, Bmatrix, matrix, cases
    std::vector<std::vector<std::string>> rows;
};

bool TryParseMatrix(const std::string& tex, MatrixData& out, std::string& prefix, std::string& suffix) {
    const char* envs[] = {"pmatrix", "bmatrix", "vmatrix", "Bmatrix", "Vmatrix", "matrix", "cases", "aligned"};
    for (const char* env : envs) {
        std::string bTag = std::string("\\begin{") + env + "}";
        std::string eTag = std::string("\\end{") + env + "}";
        size_t bPos = tex.find(bTag);
        if (bPos == std::string::npos) continue;
        size_t ePos = tex.find(eTag, bPos + bTag.size());
        if (ePos == std::string::npos) continue;

        prefix = Trim(tex.substr(0, bPos));
        suffix = Trim(tex.substr(ePos + eTag.size()));
        std::string body = Trim(tex.substr(bPos + bTag.size(), ePos - (bPos + bTag.size())));

        out.env = env;
        out.rows.clear();

        // Split rows by `\\`
        size_t cur = 0;
        while (cur <= body.size()) {
            size_t sep = body.find("\\\\", cur);
            std::string rowStr = (sep == std::string::npos) ? body.substr(cur) : body.substr(cur, sep - cur);
            rowStr = Trim(rowStr);
            if (!rowStr.empty()) {
                std::vector<std::string> cols;
                size_t cpos = 0;
                while (cpos <= rowStr.size()) {
                    size_t amp = rowStr.find('&', cpos);
                    std::string cell = (amp == std::string::npos) ? rowStr.substr(cpos) : rowStr.substr(cpos, amp - cpos);
                    cols.push_back(CleanLatexToUnicode(Trim(cell)));
                    if (amp == std::string::npos) break;
                    cpos = amp + 1;
                }
                out.rows.push_back(std::move(cols));
            }
            if (sep == std::string::npos) break;
            cur = sep + 2;
        }
        return !out.rows.empty();
    }
    return false;
}

void DrawMatrixVisual(const MatrixData& mat, const std::string& prefix, const std::string& suffix,
                      const ThemePalette& pal, float ui_scale) {
    size_t maxCols = 0;
    for (const auto& r : mat.rows) maxCols = std::max(maxCols, r.size());
    if (maxCols == 0) return;

    std::vector<float> colW(maxCols, 24.0f * ui_scale);
    float rowH = ImGui::GetTextLineHeight() + 8.0f * ui_scale;
    float colGap = 18.0f * ui_scale;

    for (const auto& r : mat.rows) {
        for (size_t c = 0; c < r.size(); ++c) {
            ImVec2 sz = ImGui::CalcTextSize(r[c].c_str());
            colW[c] = std::max(colW[c], sz.x + 10.0f * ui_scale);
        }
    }

    float matW = 0.0f;
    for (size_t c = 0; c < maxCols; ++c) {
        matW += colW[c];
        if (c + 1 < maxCols) matW += colGap;
    }
    float bracketW = (mat.env == "aligned" || mat.env == "matrix") ? 6.0f * ui_scale : 14.0f * ui_scale;
    float matH = rowH * (float)mat.rows.size() + 8.0f * ui_scale;

    std::string preClean = CleanLatexToUnicode(prefix);
    std::string sufClean = CleanLatexToUnicode(suffix);
    float preW = preClean.empty() ? 0.0f : (ImGui::CalcTextSize(preClean.c_str()).x + 10.0f * ui_scale);
    float sufW = sufClean.empty() ? 0.0f : (ImGui::CalcTextSize(sufClean.c_str()).x + 10.0f * ui_scale);

    float availW = ImGui::GetContentRegionAvail().x;
    float totalW = preW + bracketW * 2.0f + matW + sufW;
    float cardH = matH + 16.0f * ui_scale;
    ImVec2 curPos = ImGui::GetCursorScreenPos();
    ImDrawList* dl = ImGui::GetWindowDrawList();

    // Math card container
    dl->AddRectFilled(curPos, ImVec2(curPos.x + availW, curPos.y + cardH), Col32(pal.math_bg), pal.card_rounding * ui_scale * 0.7f);
    dl->AddRect(curPos, ImVec2(curPos.x + availW, curPos.y + cardH), Col32(pal.accent, 0.35f), pal.card_rounding * ui_scale * 0.7f, 0, 1.0f);

    float startX = curPos.x + std::max(10.0f * ui_scale, (availW - totalW) * 0.5f);
    float topY = curPos.y + 8.0f * ui_scale;
    float midY = topY + matH * 0.5f;
    ImU32 txtCol = Col32(pal.text);
    ImU32 brkCol = Col32(pal.accent, 0.95f);

    if (!preClean.empty()) {
        dl->AddText(ImVec2(startX, midY - ImGui::GetTextLineHeight() * 0.5f), txtCol, preClean.c_str());
        startX += preW;
    }

    float bxL = startX;
    float bxR = startX + bracketW + matW + bracketW;
    float y0 = topY + 2.0f * ui_scale;
    float y1 = topY + matH - 2.0f * ui_scale;
    float stroke = 2.0f * (ui_scale * 0.65f);

    // Draw authentic vector brackets!
    if (mat.env == "bmatrix") {
        float hook = 6.0f * ui_scale;
        dl->AddLine(ImVec2(bxL + hook, y0), ImVec2(bxL + 2.0f, y0), brkCol, stroke);
        dl->AddLine(ImVec2(bxL + 2.0f, y0), ImVec2(bxL + 2.0f, y1), brkCol, stroke);
        dl->AddLine(ImVec2(bxL + 2.0f, y1), ImVec2(bxL + hook, y1), brkCol, stroke);

        dl->AddLine(ImVec2(bxR - hook, y0), ImVec2(bxR - 2.0f, y0), brkCol, stroke);
        dl->AddLine(ImVec2(bxR - 2.0f, y0), ImVec2(bxR - 2.0f, y1), brkCol, stroke);
        dl->AddLine(ImVec2(bxR - 2.0f, y1), ImVec2(bxR - hook, y1), brkCol, stroke);
    } else if (mat.env == "pmatrix") {
        float bend = 7.0f * ui_scale;
        dl->AddBezierCubic(ImVec2(bxL + bend, y0), ImVec2(bxL, y0 + (y1 - y0) * 0.25f),
                           ImVec2(bxL, y0 + (y1 - y0) * 0.75f), ImVec2(bxL + bend, y1), brkCol, stroke);
        dl->AddBezierCubic(ImVec2(bxR - bend, y0), ImVec2(bxR, y0 + (y1 - y0) * 0.25f),
                           ImVec2(bxR, y0 + (y1 - y0) * 0.75f), ImVec2(bxR - bend, y1), brkCol, stroke);
    } else if (mat.env == "vmatrix" || mat.env == "Vmatrix") {
        dl->AddLine(ImVec2(bxL + 4.0f, y0), ImVec2(bxL + 4.0f, y1), brkCol, stroke);
        dl->AddLine(ImVec2(bxR - 4.0f, y0), ImVec2(bxR - 4.0f, y1), brkCol, stroke);
        if (mat.env == "Vmatrix") {
            dl->AddLine(ImVec2(bxL + 9.0f, y0), ImVec2(bxL + 9.0f, y1), brkCol, stroke);
            dl->AddLine(ImVec2(bxR - 9.0f, y0), ImVec2(bxR - 9.0f, y1), brkCol, stroke);
        }
    } else if (mat.env == "cases" || mat.env == "Bmatrix") {
        float xMid = bxL + 4.0f;
        float bend = 6.0f * ui_scale;
        dl->AddBezierCubic(ImVec2(xMid + bend, y0), ImVec2(xMid, y0), ImVec2(xMid + bend, midY), ImVec2(xMid - 2.0f, midY), brkCol, stroke);
        dl->AddBezierCubic(ImVec2(xMid - 2.0f, midY), ImVec2(xMid + bend, midY), ImVec2(xMid, y1), ImVec2(xMid + bend, y1), brkCol, stroke);
        if (mat.env == "Bmatrix") {
            float rx = bxR - 4.0f;
            dl->AddBezierCubic(ImVec2(rx - bend, y0), ImVec2(rx, y0), ImVec2(rx - bend, midY), ImVec2(rx + 2.0f, midY), brkCol, stroke);
            dl->AddBezierCubic(ImVec2(rx + 2.0f, midY), ImVec2(rx - bend, midY), ImVec2(rx, y1), ImVec2(rx - bend, y1), brkCol, stroke);
        }
    }

    // Draw matrix cells aligned by column
    for (size_t r = 0; r < mat.rows.size(); ++r) {
        float cx = bxL + bracketW;
        float cy = topY + 4.0f * ui_scale + (float)r * rowH + (rowH - ImGui::GetTextLineHeight()) * 0.5f;
        for (size_t c = 0; c < mat.rows[r].size(); ++c) {
            const std::string& cell = mat.rows[r][c];
            ImVec2 sz = ImGui::CalcTextSize(cell.c_str());
            float tx = (mat.env == "cases" || mat.env == "aligned") ? cx : (cx + (colW[c] - sz.x) * 0.5f);
            dl->AddText(ImVec2(tx, cy), txtCol, cell.c_str());
            cx += colW[c] + colGap;
        }
    }

    if (!sufClean.empty()) {
        dl->AddText(ImVec2(bxR + 8.0f * ui_scale, midY - ImGui::GetTextLineHeight() * 0.5f), txtCol, sufClean.c_str());
    }

    ImGui::Dummy(ImVec2(availW, cardH + 4.0f * ui_scale));
}

// Draws a stacked 2D fraction card when display math contains `\frac{num}{den}`
bool TryDrawFractionDisplay(const std::string& tex, const ThemePalette& pal, float ui_scale) {
    size_t fpos = tex.find("\\frac");
    if (fpos == std::string::npos) return false;
    // Only draw stacked 2D fraction if there is a single top-level \frac
    if (tex.find("\\frac", fpos + 5) != std::string::npos) return false;

    size_t p = fpos + 5;
    std::string numRaw, denRaw;
    if (!ExtractBraced(tex, p, numRaw) || !ExtractBraced(tex, p, denRaw)) return false;

    std::string pre = CleanLatexToUnicode(Trim(tex.substr(0, fpos)));
    std::string suf = CleanLatexToUnicode(Trim(tex.substr(p)));
    std::string num = CleanLatexToUnicode(numRaw);
    std::string den = CleanLatexToUnicode(denRaw);

    ImVec2 numSz = ImGui::CalcTextSize(num.c_str());
    ImVec2 denSz = ImGui::CalcTextSize(den.c_str());
    float fracW = std::max(numSz.x, denSz.x) + 16.0f * ui_scale;
    float preW = pre.empty() ? 0.0f : (ImGui::CalcTextSize(pre.c_str()).x + 10.0f * ui_scale);
    float sufW = suf.empty() ? 0.0f : (ImGui::CalcTextSize(suf.c_str()).x + 10.0f * ui_scale);
    float totalW = preW + fracW + sufW;
    float lineH = ImGui::GetTextLineHeight();
    float cardH = lineH * 2.0f + 26.0f * ui_scale;
    float availW = ImGui::GetContentRegionAvail().x;

    ImVec2 curPos = ImGui::GetCursorScreenPos();
    ImDrawList* dl = ImGui::GetWindowDrawList();
    dl->AddRectFilled(curPos, ImVec2(curPos.x + availW, curPos.y + cardH), Col32(pal.math_bg), pal.card_rounding * ui_scale * 0.7f);
    dl->AddRect(curPos, ImVec2(curPos.x + availW, curPos.y + cardH), Col32(pal.accent, 0.35f), pal.card_rounding * ui_scale * 0.7f, 0, 1.0f);

    float sx = curPos.x + std::max(10.0f * ui_scale, (availW - totalW) * 0.5f);
    float midY = curPos.y + cardH * 0.5f;
    ImU32 txtCol = Col32(pal.text);
    ImU32 barCol = Col32(pal.accent, 0.95f);

    if (!pre.empty()) {
        dl->AddText(ImVec2(sx, midY - lineH * 0.5f), txtCol, pre.c_str());
        sx += preW;
    }
    dl->AddText(ImVec2(sx + (fracW - numSz.x) * 0.5f, midY - lineH - 4.0f * ui_scale), txtCol, num.c_str());
    dl->AddLine(ImVec2(sx + 4.0f, midY), ImVec2(sx + fracW - 4.0f, midY), barCol, 2.0f);
    dl->AddText(ImVec2(sx + (fracW - denSz.x) * 0.5f, midY + 4.0f * ui_scale), txtCol, den.c_str());
    sx += fracW;
    if (!suf.empty()) {
        dl->AddText(ImVec2(sx + 6.0f * ui_scale, midY - lineH * 0.5f), txtCol, suf.c_str());
    }

    ImGui::Dummy(ImVec2(availW, cardH + 4.0f * ui_scale));
    return true;
}

void DrawDisplayMath(const std::string& rawTex, const ThemePalette& pal, float ui_scale) {
    std::string tex = Trim(rawTex);
    if (tex.empty()) return;

    MatrixData mat;
    std::string pre, suf;
    if (TryParseMatrix(tex, mat, pre, suf)) {
        DrawMatrixVisual(mat, pre, suf, pal, ui_scale);
        return;
    }
    if (TryDrawFractionDisplay(tex, pal, ui_scale)) {
        return;
    }

    std::string cleaned = CleanLatexToUnicode(tex);
    float availW = ImGui::GetContentRegionAvail().x;
    float padX = 12.0f * ui_scale;
    float padY = 9.0f * ui_scale;
    ImVec2 tsz = ImGui::CalcTextSize(cleaned.c_str(), nullptr, false, availW - padX * 2.0f);
    float cardH = tsz.y + padY * 2.0f;

    ImVec2 p = ImGui::GetCursorScreenPos();
    ImDrawList* dl = ImGui::GetWindowDrawList();
    dl->AddRectFilled(p, ImVec2(p.x + availW, p.y + cardH), Col32(pal.math_bg), pal.card_rounding * ui_scale * 0.7f);
    dl->AddRect(p, ImVec2(p.x + availW, p.y + cardH), Col32(pal.accent, 0.38f), pal.card_rounding * ui_scale * 0.7f, 0, 1.0f);

    float tx = (tsz.x < availW - padX * 2.0f) ? (p.x + (availW - tsz.x) * 0.5f) : (p.x + padX);
    ImGui::SetCursorScreenPos(ImVec2(tx, p.y + padY));
    ImGui::PushTextWrapPos(p.x + availW - padX);
    ImGui::TextUnformatted(cleaned.c_str());
    ImGui::PopTextWrapPos();
    ImGui::SetCursorScreenPos(ImVec2(p.x, p.y + cardH + 4.0f * ui_scale));
    ImGui::Dummy(ImVec2(1, 0));
}

void DrawInlineImage(const std::string& url, const std::string& alt, const ThemePalette& pal, float ui_scale, RichImageCache& cache) {
    GLuint tex = 0;
    int iw = 0, ih = 0;
    CachedRemoteImage::State st = CachedRemoteImage::State::Loading;
    cache.GetOrFetch(url, tex, iw, ih, st);

    float availW = ImGui::GetContentRegionAvail().x;
    if (st == CachedRemoteImage::State::Ready && tex != 0 && iw > 0 && ih > 0) {
        float maxW = std::max(80.0f, availW - 8.0f * ui_scale);
        float maxH = 260.0f * ui_scale;
        float sc = std::min(maxW / (float)iw, maxH / (float)ih);
        if (sc > 1.0f) sc = 1.0f;
        float dw = (float)iw * sc;
        float dh = (float)ih * sc;
        ImVec2 p = ImGui::GetCursorScreenPos();
        ImDrawList* dl = ImGui::GetWindowDrawList();
        dl->AddRectFilled(p, ImVec2(p.x + dw + 6.0f, p.y + dh + 6.0f), Col32(pal.code_bg), 10.0f * ui_scale);
        ImGui::SetCursorScreenPos(ImVec2(p.x + 3.0f, p.y + 3.0f));
        ImGui::Image((ImTextureID)(intptr_t)tex, ImVec2(dw, dh));
        if (!alt.empty()) {
            ImGui::TextDisabled("%s", alt.c_str());
        }
    } else if (st == CachedRemoteImage::State::Loading) {
        ImVec2 p = ImGui::GetCursorScreenPos();
        float h = 42.0f * ui_scale;
        ImDrawList* dl = ImGui::GetWindowDrawList();
        dl->AddRectFilled(p, ImVec2(p.x + availW, p.y + h), Col32(pal.code_bg), 10.0f * ui_scale);
        dl->AddText(ImVec2(p.x + 12.0f * ui_scale, p.y + (h - ImGui::GetTextLineHeight()) * 0.5f),
                    Col32(pal.text_muted), "正在加载图片...");
        ImGui::Dummy(ImVec2(availW, h + 4.0f * ui_scale));
    } else {
        ImGui::TextDisabled("[图片加载失败: %s]", alt.empty() ? url.c_str() : alt.c_str());
    }
}

// Formats an inline markdown line (cleaning inline $...$, \(...\), **bold**, `code`, \boxed{...})
void RenderRichInlineLine(const std::string& line, const ThemePalette& pal, float ui_scale, RichImageCache& cache) {
    // Check if line contains markdown image ![alt](url)
    size_t imgStart = line.find("![");
    if (imgStart != std::string::npos) {
        size_t mid = line.find("](", imgStart + 2);
        size_t end = (mid != std::string::npos) ? line.find(')', mid + 2) : std::string::npos;
        if (mid != std::string::npos && end != std::string::npos) {
            std::string before = Trim(line.substr(0, imgStart));
            std::string alt = line.substr(imgStart + 2, mid - (imgStart + 2));
            std::string url = Trim(line.substr(mid + 2, end - (mid + 2)));
            std::string after = Trim(line.substr(end + 1));
            if (!before.empty()) RenderRichInlineLine(before, pal, ui_scale, cache);
            if (url.rfind("http://", 0) == 0 || url.rfind("https://", 0) == 0) {
                DrawInlineImage(url, alt, pal, ui_scale, cache);
            }
            if (!after.empty()) RenderRichInlineLine(after, pal, ui_scale, cache);
            return;
        }
    }

    // Check bare http(s) image URL on its own line
    std::string trimmed = Trim(line);
    if (IsLikelyImageURL(trimmed)) {
        DrawInlineImage(trimmed, "", pal, ui_scale, cache);
        return;
    }

    // Detect \boxed{...} highlight pill!
    std::string boxedAns;
    size_t bpos = line.find("\\boxed{");
    if (bpos != std::string::npos) {
        size_t p = bpos + 6;
        ExtractBraced(line, p, boxedAns);
    }

    // Transform inline $...$ and \(...\) and strip markdown bold/code markers cleanly
    std::string out;
    out.reserve(line.size() + 32);
    size_t i = 0;
    while (i < line.size()) {
        if (line[i] == '$' && (i + 1 >= line.size() || line[i + 1] != '$')) {
            size_t end = line.find('$', i + 1);
            if (end != std::string::npos) {
                out += CleanLatexToUnicode(line.substr(i + 1, end - (i + 1)));
                i = end + 1;
                continue;
            }
        }
        if (i + 1 < line.size() && line[i] == '\\' && line[i + 1] == '(') {
            size_t end = line.find("\\)", i + 2);
            if (end != std::string::npos) {
                out += CleanLatexToUnicode(line.substr(i + 2, end - (i + 2)));
                i = end + 2;
                continue;
            }
        }
        if (i + 1 < line.size() && line[i] == '*' && line[i + 1] == '*') {
            i += 2;
            continue;
        }
        if (line[i] == '`') {
            i += 1;
            continue;
        }
        out.push_back(line[i++]);
    }

    if (!boxedAns.empty()) {
        // Highlighted core-answer banner!
        std::string ansClean = CleanLatexToUnicode(boxedAns);
        std::string cleanLine = out;
        ReplaceAll(cleanLine, "【" + ansClean + "】", ansClean);
        float availW = ImGui::GetContentRegionAvail().x;
        float pad = 10.0f * ui_scale;
        ImVec2 tsz = ImGui::CalcTextSize(cleanLine.c_str(), nullptr, false, availW - pad * 2.0f);
        float h = tsz.y + pad * 1.6f;
        ImVec2 pos = ImGui::GetCursorScreenPos();
        ImDrawList* dl = ImGui::GetWindowDrawList();
        dl->AddRectFilled(pos, ImVec2(pos.x + availW, pos.y + h), Col32(pal.accent_soft), 10.0f * ui_scale);
        dl->AddRect(pos, ImVec2(pos.x + availW, pos.y + h), Col32(pal.accent, 0.85f), 10.0f * ui_scale, 0, 1.5f);
        ImGui::SetCursorScreenPos(ImVec2(pos.x + pad, pos.y + pad * 0.8f));
        ImGui::PushTextWrapPos(pos.x + availW - pad);
        ImGui::TextColored(pal.text, "%s", cleanLine.c_str());
        ImGui::PopTextWrapPos();
        ImGui::SetCursorScreenPos(ImVec2(pos.x, pos.y + h + 4.0f * ui_scale));
        ImGui::Dummy(ImVec2(1, 0));
        return;
    }

    ImGui::TextWrapped("%s", out.c_str());
}

} // namespace

// ---------- RichImageCache ----------

RichImageCache::~RichImageCache() {
    ClearAll();
}

void RichImageCache::ClearAll() {
    std::lock_guard<std::mutex> lk(mu_);
    for (auto& kv : items_) {
        if (kv.second.tex_id != 0) {
            glDeleteTextures(1, &kv.second.tex_id);
            kv.second.tex_id = 0;
        }
    }
    items_.clear();
}

void RichImageCache::PumpUploads() {
    std::lock_guard<std::mutex> lk(mu_);
    for (auto& kv : items_) {
        auto& item = kv.second;
        if (item.state == CachedRemoteImage::State::Ready && item.tex_id == 0 && !item.pending_rgba.empty()) {
            GLuint tex = 0;
            glGenTextures(1, &tex);
            glBindTexture(GL_TEXTURE_2D, tex);
            glTexParameteri(GL_TEXTURE_2D, GL_TEXTURE_MIN_FILTER, GL_LINEAR);
            glTexParameteri(GL_TEXTURE_2D, GL_TEXTURE_MAG_FILTER, GL_LINEAR);
            glTexParameteri(GL_TEXTURE_2D, GL_TEXTURE_WRAP_S, GL_CLAMP_TO_EDGE);
            glTexParameteri(GL_TEXTURE_2D, GL_TEXTURE_WRAP_T, GL_CLAMP_TO_EDGE);
            glTexImage2D(GL_TEXTURE_2D, 0, GL_RGBA, item.width, item.height, 0, GL_RGBA, GL_UNSIGNED_BYTE, item.pending_rgba.data());
            glBindTexture(GL_TEXTURE_2D, 0);
            item.tex_id = tex;
            item.pending_rgba.clear();
            item.pending_rgba.shrink_to_fit();
        }
    }
}

bool RichImageCache::GetOrFetch(const std::string& url, GLuint& out_tex, int& out_w, int& out_h, CachedRemoteImage::State& out_state) {
    bool shouldFetch = false;
    {
        std::lock_guard<std::mutex> lk(mu_);
        auto it = items_.find(url);
        if (it != items_.end()) {
            out_tex = it->second.tex_id;
            out_w = it->second.width;
            out_h = it->second.height;
            out_state = it->second.state;
            return out_state == CachedRemoteImage::State::Ready && out_tex != 0;
        }
        // Simple cap to protect GPU memory
        if (items_.size() >= 16) {
            for (auto& kv : items_) {
                if (kv.second.tex_id != 0) glDeleteTextures(1, &kv.second.tex_id);
            }
            items_.clear();
        }
        CachedRemoteImage entry;
        entry.state = CachedRemoteImage::State::Loading;
        items_[url] = std::move(entry);
        shouldFetch = true;
    }

    if (shouldFetch) {
        std::thread([this, url]() {
            std::vector<uint8_t> raw;
            std::string err;
            bool ok = AgentIPC::HttpGetBinary("/local/fetch-image?url=" + UrlEncode(url), raw, err, 12);
            std::lock_guard<std::mutex> lk(mu_);
            auto it = items_.find(url);
            if (it == items_.end()) return;
            if (ok && raw.size() > 8) {
                uint32_t w = (uint32_t)raw[0] | ((uint32_t)raw[1] << 8) | ((uint32_t)raw[2] << 16) | ((uint32_t)raw[3] << 24);
                uint32_t h = (uint32_t)raw[4] | ((uint32_t)raw[5] << 8) | ((uint32_t)raw[6] << 16) | ((uint32_t)raw[7] << 24);
                if (w > 0 && h > 0 && w <= 2048 && h <= 2048 && raw.size() == 8 + (size_t)w * (size_t)h * 4) {
                    it->second.width = (int)w;
                    it->second.height = (int)h;
                    it->second.pending_rgba.assign(raw.begin() + 8, raw.end());
                    it->second.state = CachedRemoteImage::State::Ready;
                    return;
                }
            }
            it->second.state = CachedRemoteImage::State::Failed;
            it->second.error = err;
        }).detach();
    }

    out_tex = 0;
    out_w = out_h = 0;
    out_state = CachedRemoteImage::State::Loading;
    return false;
}

// ---------- LaTeX -> Clean Unicode Math ----------

std::string CleanLatexToUnicode(const std::string& tex) {
    std::string s = tex;

    // Handle \boxed{x} -> 【x】
    for (;;) {
        size_t pos = s.find("\\boxed");
        if (pos == std::string::npos) break;
        size_t p = pos + 6;
        std::string inner;
        if (ExtractBraced(s, p, inner)) {
            s.replace(pos, p - pos, "【" + CleanLatexToUnicode(inner) + "】");
        } else {
            s.erase(pos, 6);
        }
    }

    // Handle \frac{a}{b} -> (a)/(b) or a/b inline
    for (;;) {
        size_t pos = s.find("\\frac");
        if (pos == std::string::npos) pos = s.find("\\dfrac");
        if (pos == std::string::npos) pos = s.find("\\tfrac");
        if (pos == std::string::npos) break;
        size_t cmdLen = (s[pos + 1] == 'f') ? 5 : 6;
        size_t p = pos + cmdLen;
        std::string a, b;
        if (ExtractBraced(s, p, a) && ExtractBraced(s, p, b)) {
            a = CleanLatexToUnicode(a);
            b = CleanLatexToUnicode(b);
            std::string rep = (a.size() <= 3 && b.size() <= 3 && a.find(' ') == std::string::npos && b.find(' ') == std::string::npos)
                ? (a + "/" + b)
                : ("(" + a + ")/(" + b + ")");
            s.replace(pos, p - pos, rep);
        } else {
            s.erase(pos, cmdLen);
        }
    }

    // Handle \sqrt[n]{x} and \sqrt{x}
    for (;;) {
        size_t pos = s.find("\\sqrt");
        if (pos == std::string::npos) break;
        size_t p = pos + 5;
        std::string idx;
        if (p < s.size() && s[p] == '[') {
            size_t rb = s.find(']', p + 1);
            if (rb != std::string::npos) {
                idx = s.substr(p + 1, rb - (p + 1));
                p = rb + 1;
            }
        }
        std::string inner;
        if (ExtractBraced(s, p, inner)) {
            inner = CleanLatexToUnicode(inner);
            std::string prefix = idx.empty() ? "√" : (ToSuperscript(idx) + "√");
            std::string rep = (inner.size() <= 2) ? (prefix + inner) : (prefix + "(" + inner + ")");
            s.replace(pos, p - pos, rep);
        } else {
            s.replace(pos, 5, "√");
        }
    }

    // Unwrap formatting wrappers: \text{}, \mathrm{}, \mathbf{}, \mathbb{}, \operatorname{}, \boldsymbol{}
    const char* wrappers[] = {"\\text", "\\mathrm", "\\mathbf", "\\mathit", "\\boldsymbol", "\\operatorname", "\\mathcal", "\\mathsf"};
    for (const char* w : wrappers) {
        size_t wl = std::strlen(w);
        for (;;) {
            size_t pos = s.find(w);
            if (pos == std::string::npos) break;
            size_t p = pos + wl;
            std::string inner;
            if (ExtractBraced(s, p, inner)) {
                s.replace(pos, p - pos, inner);
            } else {
                s.erase(pos, wl);
            }
        }
    }
    ReplaceAll(s, "\\mathbb{R}", "ℝ");
    ReplaceAll(s, "\\mathbb{Z}", "ℤ");
    ReplaceAll(s, "\\mathbb{N}", "ℕ");
    ReplaceAll(s, "\\mathbb{Q}", "ℚ");
    ReplaceAll(s, "\\mathbb{C}", "ℂ");

    // Strip sizing commands
    ReplaceAll(s, "\\left", "");
    ReplaceAll(s, "\\right", "");
    ReplaceAll(s, "\\big", "");
    ReplaceAll(s, "\\Big", "");
    ReplaceAll(s, "\\displaystyle", "");
    ReplaceAll(s, "\\quad", "  ");
    ReplaceAll(s, "\\qquad", "    ");
    ReplaceAll(s, "\\,", " ");
    ReplaceAll(s, "\\;", " ");
    ReplaceAll(s, "\\:", " ");
    ReplaceAll(s, "\\!", "");
    ReplaceAll(s, "\\%", "%");
    ReplaceAll(s, "\\{", "{");
    ReplaceAll(s, "\\}", "}");

    // Mathematical symbols & Greek letters (longer commands first!)
    static const std::pair<const char*, const char*> kSyms[] = {
        {"\\Leftrightarrow", "⇔"}, {"\\leftrightarrow", "↔"},
        {"\\Rightarrow", "⇒"},     {"\\Leftarrow", "⇐"},
        {"\\rightarrow", "→"},     {"\\leftarrow", "←"},     {"\\mapsto", "↦"}, {"\\to", "→"},
        {"\\subseteq", "⊆"},       {"\\supseteq", "⊇"},      {"\\subset", "⊂"}, {"\\supset", "⊃"},
        {"\\notin", "∉"},          {"\\in", "∈"},
        {"\\emptyset", "∅"},       {"\\varnothing", "∅"},
        {"\\forall", "∀"},         {"\\exists", "∃"},
        {"\\approx", "≈"},         {"\\equiv", "≡"},         {"\\propto", "∝"}, {"\\sim", "∼"},
        {"\\neq", "≠"},            {"\\ne", "≠"},
        {"\\leq", "≤"},            {"\\le", "≤"},
        {"\\geq", "≥"},            {"\\ge", "≥"},
        {"\\pm", "±"},             {"\\mp", "∓"},
        {"\\times", "×"},          {"\\div", "÷"},           {"\\cdot", "·"},   {"\\ast", "*"},
        {"\\infty", "∞"},          {"\\partial", "∂"},       {"\\nabla", "∇"},
        {"\\sum", "∑"},            {"\\prod", "∏"},          {"\\int", "∫"},
        {"\\cup", "∪"},            {"\\cap", "∩"},
        {"\\angle", "∠"},          {"\\triangle", "△"},      {"\\perp", "⊥"},   {"\\parallel", "∥"},
        {"\\degree", "°"},         {"^\\circ", "°"},         {"\\circ", "°"},
        {"\\therefore", "∴"},      {"\\because", "∵"},       {"\\cdots", "⋯"},  {"\\ldots", "…"}, {"\\dots", "…"},
        {"\\alpha", "α"},   {"\\beta", "β"},    {"\\gamma", "γ"},   {"\\delta", "δ"},
        {"\\epsilon", "ε"}, {"\\varepsilon", "ε"}, {"\\zeta", "ζ"}, {"\\eta", "η"},
        {"\\theta", "θ"},   {"\\vartheta", "θ"},{"\\iota", "ι"},    {"\\kappa", "κ"},
        {"\\lambda", "λ"},  {"\\mu", "μ"},      {"\\nu", "ν"},      {"\\xi", "ξ"},
        {"\\pi", "π"},      {"\\rho", "ρ"},     {"\\sigma", "σ"},   {"\\tau", "τ"},
        {"\\upsilon", "υ"}, {"\\phi", "φ"},     {"\\varphi", "φ"},  {"\\chi", "χ"},
        {"\\psi", "ψ"},     {"\\omega", "ω"},
        {"\\Gamma", "Γ"},   {"\\Delta", "Δ"},   {"\\Theta", "Θ"},   {"\\Lambda", "Λ"},
        {"\\Xi", "Ξ"},      {"\\Pi", "Π"},      {"\\Sigma", "Σ"},   {"\\Phi", "Φ"},
        {"\\Psi", "Ψ"},     {"\\Omega", "Ω"},
        {"\\sin", "sin"},   {"\\cos", "cos"},   {"\\tan", "tan"},   {"\\cot", "cot"},
        {"\\sec", "sec"},   {"\\csc", "csc"},   {"\\log", "log"},   {"\\ln", "ln"},
        {"\\lim", "lim"},   {"\\max", "max"},   {"\\min", "min"},   {"\\det", "det"},
    };
    for (const auto& kv : kSyms) {
        ReplaceAll(s, kv.first, kv.second);
    }

    // Superscripts & Subscripts (`^{...}`, `^2`, `_{...}`, `_1`)
    std::string res;
    res.reserve(s.size() + 16);
    for (size_t i = 0; i < s.size();) {
        if ((s[i] == '^' || s[i] == '_') && i + 1 < s.size()) {
            bool isSup = (s[i] == '^');
            size_t p = i + 1;
            std::string inner;
            if (s[p] == '{' && ExtractBraced(s, p, inner)) {
                res += isSup ? ToSuperscript(inner) : ToSubscript(inner);
                i = p;
                continue;
            } else if (std::isalnum((unsigned char)s[p])) {
                std::string one(1, s[p]);
                res += isSup ? ToSuperscript(one) : ToSubscript(one);
                i += 2;
                continue;
            }
        }
        res.push_back(s[i++]);
    }
    return Trim(res);
}

// ---------- Rich Markdown Renderer ----------

void RenderRichMarkdown(const std::string& markdown,
                        const ThemePalette& pal,
                        float ui_scale,
                        RichImageCache& img_cache) {
    if (markdown.empty()) return;

    std::istringstream iss(markdown);
    std::vector<std::string> lines;
    std::string ln;
    while (std::getline(iss, ln)) {
        if (!ln.empty() && ln.back() == '\r') ln.pop_back();
        lines.push_back(std::move(ln));
    }

    bool inCode = false;
    std::string codeBuf;
    bool inMath = false;
    std::string mathBuf;

    auto flushCode = [&]() {
        if (codeBuf.empty()) return;
        float availW = ImGui::GetContentRegionAvail().x;
        float pad = 10.0f * ui_scale;
        ImVec2 tsz = ImGui::CalcTextSize(codeBuf.c_str(), nullptr, false, availW - pad * 2.0f - 4.0f);
        float h = tsz.y + pad * 2.0f;
        ImVec2 pos = ImGui::GetCursorScreenPos();
        ImDrawList* dl = ImGui::GetWindowDrawList();
        dl->AddRectFilled(pos, ImVec2(pos.x + availW, pos.y + h), Col32(pal.code_bg), 10.0f * ui_scale);
        dl->AddRectFilled(pos, ImVec2(pos.x + 4.0f * ui_scale, pos.y + h), Col32(pal.accent, 0.85f), 2.0f * ui_scale);
        ImGui::SetCursorScreenPos(ImVec2(pos.x + pad + 4.0f * ui_scale, pos.y + pad));
        ImGui::PushTextWrapPos(pos.x + availW - pad);
        ImGui::TextUnformatted(codeBuf.c_str());
        ImGui::PopTextWrapPos();
        ImGui::SetCursorScreenPos(ImVec2(pos.x, pos.y + h + 5.0f * ui_scale));
        ImGui::Dummy(ImVec2(1, 0));
        codeBuf.clear();
    };

    for (size_t i = 0; i < lines.size(); ++i) {
        const std::string& raw = lines[i];
        std::string t = Trim(raw);

        // Code fence ```
        if (t.rfind("```", 0) == 0) {
            if (inCode) {
                flushCode();
                inCode = false;
            } else {
                inCode = true;
                codeBuf.clear();
            }
            continue;
        }
        if (inCode) {
            if (!codeBuf.empty()) codeBuf.push_back('\n');
            codeBuf += raw;
            continue;
        }

        // Display math blocks: $$ ... $$ or \[ ... \]
        if (inMath) {
            size_t endDD = t.find("$$");
            size_t endBr = t.find("\\]");
            if (endDD != std::string::npos || endBr != std::string::npos) {
                size_t cut = (endDD != std::string::npos) ? endDD : endBr;
                if (cut > 0) {
                    if (!mathBuf.empty()) mathBuf.push_back('\n');
                    mathBuf += t.substr(0, cut);
                }
                DrawDisplayMath(mathBuf, pal, ui_scale);
                mathBuf.clear();
                inMath = false;
            } else {
                if (!mathBuf.empty()) mathBuf.push_back('\n');
                mathBuf += raw;
            }
            continue;
        }
        if (t.rfind("$$", 0) == 0 || t.rfind("\\[", 0) == 0) {
            std::string rest = Trim(t.substr(2));
            size_t closePos = (t[0] == '$') ? rest.find("$$") : rest.find("\\]");
            if (closePos != std::string::npos) {
                DrawDisplayMath(rest.substr(0, closePos), pal, ui_scale);
            } else {
                inMath = true;
                mathBuf = rest;
            }
            continue;
        }
        // Single-line \begin{...matrix} without $$ wrapper
        if (t.find("\\begin{") != std::string::npos && (t.find("matrix}") != std::string::npos || t.find("cases}") != std::string::npos)) {
            if (t.find("\\end{") != std::string::npos) {
                DrawDisplayMath(t, pal, ui_scale);
            } else {
                inMath = true;
                mathBuf = raw;
            }
            continue;
        }

        if (t.empty()) {
            ImGui::Dummy(ImVec2(0, 4.0f * ui_scale));
            continue;
        }

        // Markdown Table (`| col1 | col2 |`)
        if (t.front() == '|' && t.back() == '|' && i + 1 < lines.size() && Trim(lines[i + 1]).find("---") != std::string::npos) {
            std::vector<std::vector<std::string>> tableRows;
            size_t j = i;
            while (j < lines.size()) {
                std::string rt = Trim(lines[j]);
                if (rt.size() < 2 || rt.front() != '|' || rt.back() != '|') break;
                if (j == i + 1 && rt.find("---") != std::string::npos) { ++j; continue; }
                std::vector<std::string> cells;
                size_t p = 1;
                while (p < rt.size()) {
                    size_t bar = rt.find('|', p);
                    if (bar == std::string::npos) break;
                    cells.push_back(CleanLatexToUnicode(Trim(rt.substr(p, bar - p))));
                    p = bar + 1;
                }
                if (!cells.empty()) tableRows.push_back(std::move(cells));
                ++j;
            }
            if (!tableRows.empty() && !tableRows[0].empty()) {
                int nCols = (int)tableRows[0].size();
                if (ImGui::BeginTable(("md_tbl_" + std::to_string(i)).c_str(), nCols,
                                      ImGuiTableFlags_Borders | ImGuiTableFlags_RowBg | ImGuiTableFlags_SizingStretchSame)) {
                    for (int c = 0; c < nCols; ++c) {
                        ImGui::TableSetupColumn(tableRows[0][c].c_str());
                    }
                    ImGui::TableHeadersRow();
                    for (size_t r = 1; r < tableRows.size(); ++r) {
                        ImGui::TableNextRow();
                        for (int c = 0; c < nCols && c < (int)tableRows[r].size(); ++c) {
                            ImGui::TableSetColumnIndex(c);
                            ImGui::TextWrapped("%s", tableRows[r][c].c_str());
                        }
                    }
                    ImGui::EndTable();
                }
                ImGui::Dummy(ImVec2(0, 4.0f * ui_scale));
                i = j - 1;
                continue;
            }
        }

        // Headings (#, ##, ###)
        if (t.rfind("### ", 0) == 0 || t.rfind("## ", 0) == 0 || t.rfind("# ", 0) == 0) {
            size_t sp = t.find(' ');
            std::string title = CleanLatexToUnicode(Trim(t.substr(sp + 1)));
            ImGui::Dummy(ImVec2(0, 3.0f * ui_scale));
            ImGui::TextColored(pal.accent, "▌ %s", title.c_str());
            ImGui::Separator();
            continue;
        }

        // Horizontal rule
        if (t == "---" || t == "***" || t == "___") {
            ImGui::Separator();
            continue;
        }

        // Blockquote (> ...)
        if (t.rfind("> ", 0) == 0) {
            std::string body = t.substr(2);
            ImVec2 pos = ImGui::GetCursorScreenPos();
            float availW = ImGui::GetContentRegionAvail().x;
            ImGui::SetCursorScreenPos(ImVec2(pos.x + 12.0f * ui_scale, pos.y));
            ImGui::PushStyleColor(ImGuiCol_Text, pal.text_muted);
            RenderRichInlineLine(body, pal, ui_scale, img_cache);
            ImGui::PopStyleColor();
            float endY = ImGui::GetCursorScreenPos().y;
            ImGui::GetWindowDrawList()->AddRectFilled(
                ImVec2(pos.x + 2.0f * ui_scale, pos.y + 2.0f),
                ImVec2(pos.x + 6.0f * ui_scale, std::max(pos.y + ImGui::GetTextLineHeight(), endY - 2.0f)),
                Col32(pal.accent, 0.75f), 2.0f
            );
            continue;
        }

        // Bullet list (- / * / •)
        if (t.rfind("- ", 0) == 0 || t.rfind("* ", 0) == 0) {
            std::string item = "• " + t.substr(2);
            ImGui::Indent(8.0f * ui_scale);
            RenderRichInlineLine(item, pal, ui_scale, img_cache);
            ImGui::Unindent(8.0f * ui_scale);
            continue;
        }

        // Normal rich paragraph
        RenderRichInlineLine(raw, pal, ui_scale, img_cache);
    }

    if (inCode) flushCode();
    if (inMath && !mathBuf.empty()) DrawDisplayMath(mathBuf, pal, ui_scale);
}
