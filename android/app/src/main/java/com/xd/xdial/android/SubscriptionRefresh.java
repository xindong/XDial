package com.xd.xdial.android;

import android.app.AlertDialog;
import android.content.Context;
import android.content.Intent;
import android.widget.*;
import java.util.HashSet;
import java.util.UUID;
import libbox.Libbox;
import org.json.*;

final class SubscriptionRefresh {
 static final String KEY="android_subscription_catalog";
 private static final HashSet<String> running=new HashSet<>();

 private static JSONArray catalog(JSONObject profile)throws JSONException{
  return profile.has(KEY)?profile.getJSONArray(KEY):new JSONArray();
 }
 private static JSONArray array(JSONObject object,String key)throws JSONException{
  return object.isNull(key)?new JSONArray():object.getJSONArray(key);
 }
 static JSONArray summaries(JSONObject profile)throws JSONException{
  JSONArray entries=catalog(profile),out=new JSONArray();
  for(int pos=0;pos<entries.length();pos++){
   JSONObject entry=entries.getJSONObject(pos);out.put(new JSONObject().put("id",entry.getString("id")).put("name",entry.getString("name"))
    .put("node_count",array(entry,"lines").length()).put("group_count",array(entry,"proxy_groups").length()).put("rule_count",array(entry,"rules").length()).put("updated_at",entry.optLong("updated_at")));
  }return out;
 }
 static void open(LinesRulesActivity host,String id){
  if(TunnelService.active||TunnelService.settingUp){notice(host,host.t("请先断开连接并结束设置。","Disconnect and finish setup first."));return;}
  String scope=host.t("下载订阅不会自动更改当前场景。在场景编辑器中选择整份订阅，而不是其中一个节点，才能使用订阅的出口策略。","Downloading a subscription does not change your current scenario. Choose the whole subscription, rather than an individual node, to use its exit policy.");
  if(id!=null){new AlertDialog.Builder(host).setTitle(host.t("刷新订阅？","Refresh subscription?")).setMessage(scope)
   .setNegativeButton(android.R.string.cancel,null).setPositiveButton(host.t("刷新","Refresh"),(dialog,which)->start(host,id)).show();return;}
  host.startActivity(new Intent(host,AddSubscriptionActivity.class));
  host.overridePendingTransition(0,0);
 }
 private static JSONObject find(JSONArray entries,String key,String value)throws JSONException{
  for(int pos=0;pos<entries.length();pos++){JSONObject entry=entries.getJSONObject(pos);if(value.equals(entry.optString(key)))return entry;}return null;
 }
 static void savePreview(Context context,String name,String url,String format,String strategy,JSONObject parsed)throws Exception{
  if(TunnelService.active||TunnelService.settingUp)throw new IllegalStateException();
  ProfileStore store=new ProfileStore(context);String expected=store.load();JSONObject draft=new JSONObject(expected);JSONArray entries=catalog(draft);
  JSONObject entry=new JSONObject().put("id",UUID.randomUUID().toString()).put("name",name).put("url",url).put("format",format).put("strategy",strategy).put("enabled",true);
  entries.put(entry);persist(store,expected,draft,entries,entry,parsed);
 }
 private static void persist(ProfileStore store,String expected,JSONObject draft,JSONArray entries,JSONObject entry,JSONObject parsed)throws Exception{
  SubscriptionLines.merge(draft,new JSONObject(store.librarySnapshot()),entry,parsed.getJSONArray("lines"));apply(entry,parsed);
  draft.put(KEY,entries);store.saveIdleResource(expected,draft.toString());
 }
 private static void start(LinesRulesActivity host,String id){
  synchronized(running){if(!running.add(id)){notice(host,host.t("订阅正在刷新。","Refresh already in progress."));return;}}
  notice(host,host.t("正在下载订阅…","Downloading subscription…"));
  new Thread(()->{boolean saved=false;
   try{
    if(TunnelService.active||TunnelService.settingUp)throw new IllegalStateException();ProfileStore store=new ProfileStore(host);String expected=store.load();JSONObject draft=new JSONObject(expected);JSONArray entries=catalog(draft);
    JSONObject entry=find(entries,"id",id);if(entry==null)throw new JSONException("Invalid subscription ID");
    if(entry.optString("url").isEmpty()){host.runOnUiThread(()->notice(host,host.t("本地文件订阅没有可刷新的 URL。","Local file subscriptions have no URL to refresh.")));return;}
    String source=entry.getString("url");Libbox.validateProfileSourceURL(source);
    JSONObject parsed=new JSONObject(Libbox.parseSubscription(source,"",entry.optString("format","auto")));
    persist(store,expected,draft,entries,entry,parsed);saved=true;
   }catch(Exception ignored){}finally{synchronized(running){running.remove(id);}}
   final boolean success=saved;host.runOnUiThread(()->{if(host.isDestroyed()||host.isFinishing())return;host.reload();notice(host,success?host.t("订阅已更新。","Subscription updated."):host.t("下载、校验或保存失败。原订阅未修改，请重新刷新。","Download, validation or save failed. The previous subscription is unchanged. Refresh again."));});
  },"subscription-refresh").start();
 }
 static void apply(JSONObject entry,JSONObject parsed)throws JSONException{
  JSONArray lines=parsed.getJSONArray("lines"),groups=array(parsed,"proxy_groups"),oldGroups=array(entry,"proxy_groups");
  for(int pos=0;pos<groups.length();pos++){
   JSONObject group=groups.getJSONObject(pos),old=find(oldGroups,"name",group.getString("name"));if(old==null)continue;
   String selected=old.optString("selected");JSONArray members=array(group,"proxies");for(int member=0;member<members.length();member++)if(selected.equals(members.getString(member))){group.put("selected",selected);break;}
  }
  if(entry.has("selected")&&find(lines,"name",entry.optString("selected"))==null)entry.put("selected","");
  entry.put("lines",lines).put("proxy_groups",groups).put("rules",array(parsed,"rules")).put("updated_at",System.currentTimeMillis()/1000L);
 }
 private static void notice(LinesRulesActivity host,String message){Toast.makeText(host,message,Toast.LENGTH_LONG).show();}
}
