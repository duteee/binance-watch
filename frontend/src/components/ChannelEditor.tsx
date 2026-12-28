import { useState } from "react";
import { notifications, type Channel } from "../lib/notifications";
import { Button } from "./ui/button";
import { Dialog } from "./ui/dialog";
import { Input } from "./ui/input";
import ConfirmDialog from "./ConfirmDialog";

export default function ChannelEditor({ channel, account, onClose, onSaved }: {
  channel?: Channel; account: string; onClose: () => void; onSaved: (text: string) => void;
}) {
  const meta = channel?.managed;
  const [busy, setBusy] = useState(false);
  const [removing, setRemoving] = useState(false);
  const [error, setError] = useState("");
  const [clearCA, setClearCA] = useState(false);
  const [upload, setUpload] = useState(false);
  const [address, setAddress] = useState(meta?.address ?? "https://localhost:18444");

  async function commit(form?: HTMLFormElement) {
    if (busy) return;
    setBusy(true); setError("");
    try {
      if (form) {
        const data = new FormData(form);
        const value = (key: string) => String(data.get(key) ?? "").trim();
        const file = data.get("ca");
        const hasFile = file instanceof File && !!file.name;
        if (hasFile && (!file.size || file.size > 65536)) throw Error("根证书不能为空或超过 64 KiB");
        const certificate = hasFile ? await file.text() : "";
        if (hasFile && (!certificate.includes("BEGIN CERTIFICATE") || certificate.includes("PRIVATE KEY")))
          throw Error("请只选择 PEM 格式根证书，不能包含私钥");
        await notifications.saveChannel({ id: channel?.id, version: meta?.version ?? 0, name: value("name"),
          remoteId: value("remoteId"), token: value("token"), address: address.trim(), certificate, clearCA });
        form.reset();
        onSaved(channel ? "渠道已更新。" : "渠道已保存。可以发送测试，或新建订阅选择要接收的事件。");
      } else if (channel) {
        await notifications.deleteChannel(channel);
        onSaved("渠道已删除。");
      }
    } catch (e) { setError(e instanceof Error ? e.message : "操作失败，请重试"); }
    finally { setBusy(false); }
  }
  return <Dialog open widthClass="w-[510px]" scrollBody title={meta ? "管理采风渠道" : "添加采风渠道"} onClose={() => !busy && onClose()}
    footer={<>
      {channel && <Button variant="ghost" className="mr-auto text-danger" disabled={busy} onClick={() => { setError(""); setRemoving(true); }}>删除渠道</Button>}
      <Button variant="outline" disabled={busy} onClick={onClose}>取消</Button>
      <Button type="submit" form="channel-form" disabled={busy}>{busy ? "正在保存…" : "保存渠道"}</Button>
    </>}>
    <form id="channel-form" className="space-y-3 text-xs text-body leading-relaxed whitespace-normal"
      onSubmit={e => { e.preventDefault(); void commit(e.currentTarget); }}>
      <p className="text-muted">仅用于 <strong className="text-primary">{account}</strong>。令牌在后端加密保存，保存后不再显示。</p>
      <label className="grid gap-1">渠道名称
        <Input name="name" required defaultValue={channel?.name} maxLength={48} placeholder="如 策略观察" autoComplete="off" /></label>
      <label className="grid gap-1">渠道编号
        <Input name="remoteId" required defaultValue={meta?.remoteId} readOnly={!!meta} placeholder="从采风管理端复制渠道 UUID" autoComplete="off" /></label>
      <label className="grid gap-1">发送令牌
        <Input name="token" type="password" required={!meta || clearCA || upload} autoComplete="new-password"
          placeholder={meta ? "留空保留原令牌，更换证书时需重新填写" : "粘贴采风生成的 cf_ 开头的令牌"} /></label>
      <details className="border border-line px-3 py-2">
        <summary className="cursor-pointer text-muted [overflow-wrap:anywhere]">连接设置　{address} {meta?.customCA && " · 自定义证书"}</summary>
        <label className="grid mt-3 gap-1">采风外部地址
          <Input type="url" value={address} onChange={e => setAddress(e.target.value)} readOnly={!!meta} required /></label>
        <p className="mt-1 text-muted text-[11px]">{meta ? "更换地址或编号时，请新建渠道并重新选择订阅。" : "仅填写可信的 HTTPS 根地址，发送令牌会提交到此地址。"}</p>
        <label className="grid mt-3 gap-1">根证书（可选）
          <input type="file" name="ca" accept=".pem,.crt,.cer" disabled={clearCA} className="min-w-0 text-[11px] file:border file:border-line2 file:px-2 file:py-1 file:mr-2 file:bg-panel2"
            onChange={e => setUpload(!!e.target.files?.length)} /></label>
        {meta?.customCA && <label className="mt-2 flex gap-2 items-center">
          <input type="checkbox" checked={clearCA} disabled={upload} onChange={e => setClearCA(e.target.checked)} />移除已保存的根证书</label>}
      </details>
      {!removing && error && <p role="alert" className="text-danger">{error}</p>}
    </form>
    {removing && channel && <ConfirmDialog open danger title="删除渠道？" confirmText="确认删除" loading={busy}
      onClose={() => { if (!busy) { setRemoving(false); setError(""); } }} onConfirm={() => void commit()}
      description={<>仅删除「{account}」的「{channel.name}」。仍有订阅或待投递消息时无法删除。
        {error && <span role="alert" className="block text-danger">{error}</span>}</>} />}
  </Dialog>;
}
