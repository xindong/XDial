package com.xd.xdial.android;

import java.nio.charset.StandardCharsets;
import java.util.Iterator;
import java.util.LinkedHashMap;
import java.util.Map;
import java.util.UUID;
import org.json.*;

final class SubscriptionLines {
 private static final String OWNER="android_subscription_id";
 private static Map<String,JSONObject> nodes(String owner,JSONArray parsed)throws JSONException{
  Map<String,JSONObject> nodes=new LinkedHashMap<>();
  for(int pos=0;parsed!=null&&pos<parsed.length();pos++){
   JSONObject node=new JSONObject(parsed.getJSONObject(pos).toString());String name=node.getString("name");
   String id="sub-"+UUID.nameUUIDFromBytes((owner+":"+name).getBytes(StandardCharsets.UTF_8));
   node.put("id",id).put(OWNER,owner);
   if("anytls".equals(node.getString("type"))&&node.optBoolean("tfo"))node.put("tfo",false);
   if(nodes.put(id,node)!=null)throw new JSONException("Duplicate node");
  }return nodes;
 }
 private static boolean equal(Object left,Object right)throws JSONException{
  if(left instanceof JSONObject&&right instanceof JSONObject){JSONObject first=(JSONObject)left,second=(JSONObject)right;if(first.length()!=second.length())return false;
   for(Iterator<String> keys=first.keys();keys.hasNext();){String key=keys.next();if(!second.has(key)||!equal(first.get(key),second.get(key)))return false;}return true;}
  if(left instanceof JSONArray&&right instanceof JSONArray){JSONArray first=(JSONArray)left,second=(JSONArray)right;if(first.length()!=second.length())return false;
   for(int pos=0;pos<first.length();pos++)if(!equal(first.get(pos),second.get(pos)))return false;return true;}
  return java.util.Objects.equals(left,right);
 }
 static void merge(JSONObject draft,JSONObject library,JSONObject entry,JSONArray parsed)throws Exception{
  reconcile(draft,library,entry,parsed,false);
 }
 static void remove(JSONObject draft,JSONObject library,JSONObject entry)throws Exception{
  reconcile(draft,library,entry,null,true);
 }
 private static void reconcile(JSONObject draft,JSONObject library,JSONObject entry,JSONArray parsed,boolean removing)throws Exception{
  String owner=entry.getString("id");Map<String,JSONObject> previous=nodes(owner,entry.optBoolean("materialized")?entry.getJSONArray("lines"):null),next=nodes(owner,parsed);
  if(!removing&&next.isEmpty())throw new JSONException("No usable nodes");
  JSONArray existing=draft.getJSONArray("lines"),merged=new JSONArray();
  for(int pos=0;pos<existing.length();pos++){
   JSONObject current=existing.getJSONObject(pos);String id=current.getString("id");JSONObject old=previous.remove(id),replacement=next.remove(id);
   if(old==null){if(replacement!=null||owner.equals(current.optString(OWNER)))throw new JSONException("Ownership conflict");merged.put(current);continue;}
   if(!owner.equals(current.optString(OWNER)))throw new JSONException("Ownership changed");
   JSONObject comparison=new JSONObject(current.toString());comparison.remove("identity_profile_id");comparison.remove("identity_hostname");
   if(replacement!=null){comparison.put("enabled",old.getBoolean("enabled"));replacement.put("enabled",current.getBoolean("enabled"));}
   if(!equal(old,comparison))throw new JSONException("Local edits conflict");
   if(replacement!=null)merged.put(replacement);
   else if(LineEditor.referenced(draft,library,id)||ResourceDeletion.fetchReference(draft.optJSONArray("rule_sets"),id))throw new JSONException("Removed node is in use");
  }
  for(String missing:previous.keySet())if(next.containsKey(missing))throw new JSONException("Node was locally removed");
  for(JSONObject node:next.values())merged.put(node);
  draft.put("lines",merged);if(!removing)entry.put("materialized",true);
 }
}
