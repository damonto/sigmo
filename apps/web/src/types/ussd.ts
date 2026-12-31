export type UssdAction = 'initialize' | 'reply'

export type UssdReply = {
  reply: string
}

export type UssdExecuteResponse = UssdReply

export type UssdNotice = {
  id: string
  profileId: string
  text: string
  replyAllowed: boolean
  receivedAt: string
}
