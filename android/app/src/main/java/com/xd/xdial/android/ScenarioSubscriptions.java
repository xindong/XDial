package com.xd.xdial.android;

import java.util.LinkedHashMap;
import java.util.Map;
import org.json.*;

final class ScenarioSubscriptions {
 static final String PREFIX="android-subscription:";
 private static Map<String,JSONObject> catalog(JSONObject profile)throws JSONException {
  Map<String,JSONObject> result=new LinkedHashMap<>();JSONArray entries=profile.optJSONArray(SubscriptionRefresh.KEY);
  for(int index=0;entries!=null&&index<entries.length();index++){
   JSONObject entry=entries.getJSONObject(index);String id=entry.getString("id");
   if(id.isEmpty()||result.put(PREFIX+id,entry)!=null)throw new JSONException("Ambiguous subscription identity");
  }
  return result;
 }
 private static boolean usable(JSONObject entry)throws JSONException {
  return (!entry.has("enabled")||entry.getBoolean("enabled"))&&entry.getJSONArray("lines").length()>0;
 }
 static void choices(JSONObject profile,JSONArray choices)throws JSONException {
  for(int index=choices.length()-1;index>=0;index--)if(choices.getJSONObject(index).getString("id").startsWith(PREFIX))choices.remove(index);
  for(Map.Entry<String,JSONObject> item:catalog(profile).entrySet())choices.put(new JSONObject().put("id",item.getKey()).put("name",item.getValue().getString("name")).put("enabled",usable(item.getValue())));
 }
 static void checkAnchor(JSONObject line)throws JSONException {
  if(!line.getString("type").equals("selector")||!line.getBoolean("enabled")||!line.getString("id").equals(PREFIX+line.getString("android_subscription_anchor"))||line.getJSONArray("group_members").length()!=0||!line.optString("group_default").isEmpty())throw new JSONException("Invalid subscription target");
 }
 static String forEdit(String raw,String target)throws JSONException {
  if(!target.startsWith(PREFIX))return raw;
  JSONObject profile=new JSONObject(raw),entry=catalog(profile).get(target);
  if(entry==null||!usable(entry))throw new JSONException("Unavailable subscription");
  JSONArray lines=profile.getJSONArray("lines");
  for(int index=0;index<lines.length();index++)if(target.equals(lines.getJSONObject(index).getString("id"))){checkAnchor(lines.getJSONObject(index));return raw;}
  lines.put(new JSONObject().put("id",target).put("type","selector").put("enabled",true).put("android_subscription_anchor",entry.getString("id")).put("name",entry.getString("name")).put("group_members",new JSONArray()));
  return profile.toString();
 }
 static String runtime(String raw)throws Exception {
  JSONObject profile=new JSONObject(raw);Map<String,JSONObject> entries=catalog(profile),anchors=new LinkedHashMap<>();JSONArray lines=profile.getJSONArray("lines"),subs=new JSONArray();
  for(int index=lines.length()-1;index>=0;index--){JSONObject line=lines.getJSONObject(index);String key=line.getString("id");if(!key.startsWith(PREFIX))continue;
   checkAnchor(line);if(anchors.containsKey(key))throw new JSONException("Duplicate subscription anchor");anchors.put(key,entries.get(key));lines.remove(index);
  }
  JSONArray scenes=profile.getJSONArray("scenarios");Map<String,JSONObject> used=new LinkedHashMap<>();
  for(int index=0;index<scenes.length();index++){
   JSONObject scene=scenes.getJSONObject(index);project(scene,"default_line_id","default_subscription_id",anchors,used);
   JSONArray bindings=scene.optJSONArray("bindings");for(int pos=0;bindings!=null&&pos<bindings.length();pos++)project(bindings.getJSONObject(pos),"line_id","subscription_id",anchors,used);
  }
  if(used.isEmpty()&&anchors.isEmpty())return raw;
  if(!profile.isNull("subscriptions"))throw new JSONException("Mixed subscription catalogs");
  for(JSONObject entry:used.values()){
   JSONObject sub=new JSONObject(entry.toString());sub.put("enabled",true);if(!sub.has("strategy"))sub.put("strategy","urltest");
   String strategy=sub.getString("strategy");if(!strategy.equals("urltest")&&!strategy.equals("selector"))throw new JSONException("Unsupported subscription strategy");subs.put(sub);
  }
  profile.remove(SubscriptionRefresh.KEY);String result=profile.put("subscriptions",subs).toString();
  JSONArray compiled=new JSONObject(libbox.Libbox.subscriptionRuntimeCatalog(result)).getJSONArray("subscriptions");
  if(compiled.length()!=subs.length())throw new JSONException("Subscription cannot generate an exit");
  for(int index=0;index<compiled.length();index++){JSONObject output=compiled.getJSONObject(index);if(output.optString("main_tag").isEmpty()||output.getJSONArray("nodes").length()!=used.get(PREFIX+output.getString("id")).getJSONArray("lines").length())throw new JSONException("Incomplete subscription exit");}
  return result;
 }
 private static void project(JSONObject object,String lineKey,String subKey,Map<String,JSONObject> anchors,Map<String,JSONObject> used)throws JSONException {
  String target=object.optString(lineKey);if(!target.startsWith(PREFIX))return;
  JSONObject entry=anchors.get(target);if(entry==null||!usable(entry)||!object.optString(subKey).isEmpty())throw new JSONException("Unavailable subscription target");
  object.remove(lineKey);object.put(subKey,entry.getString("id"));used.put(target,entry);
 }
}
